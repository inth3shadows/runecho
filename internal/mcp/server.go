// Package mcp implements a minimal MCP (Model Context Protocol) server over
// stdio: newline-delimited JSON-RPC 2.0. It is deliberately small — just enough
// to expose RunEcho's read-only truth-oracle tools to Claude Code and Codex.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
)

// stderrSink is the default diagnostic destination. It is os.Stderr — never
// os.Stdout, which carries the JSON-RPC frames. var (not a literal) so the
// default can be redirected once at construction.
var stderrSink io.Writer = os.Stderr

// DefaultProtocolVersion is returned when the client does not request one (or
// requests one we don't speak).
const DefaultProtocolVersion = "2025-06-18"

// supportedProtocolVersions is the set of MCP protocol revisions this server
// will echo back on initialize. A client asking for anything outside this set
// gets DefaultProtocolVersion instead of a false claim of support.
var supportedProtocolVersions = map[string]bool{
	"2025-06-18": true,
	"2025-03-26": true,
	"2024-11-05": true,
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

// Tool is a callable MCP tool. Handler receives the raw JSON arguments object
// and returns the text payload (typically JSON) or an error (surfaced to the
// client as an isError tool result, not a transport error).
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	// Annotations carries MCP tool annotations (readOnlyHint, idempotentHint,
	// openWorldHint, etc. — see the 2025-03-26+ spec). nil means "not declared":
	// listTools omits the "annotations" key entirely rather than emitting an
	// empty object, so a tool that never opts in produces the same frame as
	// before this field existed.
	Annotations map[string]any
	Handler     func(args json.RawMessage) (string, error)
}

// Server is a minimal stdio MCP server.
type Server struct {
	name    string
	version string
	tools   map[string]Tool
	order   []string
	// log records operator-facing diagnostics (recovered tool panics, parse
	// errors, oversized frames). It MUST never write to the JSON-RPC stdout
	// stream — on stdio transport a stray stdout byte corrupts the protocol — so
	// it defaults to a stderr logger. nil means discard (set by NewServer; left
	// non-nil here defensively so a zero Server never panics on logf).
	log *log.Logger
}

// NewServer creates a server advertising the given name/version. Diagnostics go
// to stderr by default; use WithLogWriter to redirect (e.g. to a test sink or
// io.Discard). stdout stays reserved exclusively for JSON-RPC frames.
func NewServer(name, version string) *Server {
	return &Server{
		name:    name,
		version: version,
		tools:   map[string]Tool{},
		log:     log.New(stderrSink, "runecho-mcp: ", log.LstdFlags),
	}
}

// WithLogWriter redirects server diagnostics to w (e.g. os.Stderr explicitly, a
// test buffer, or io.Discard). It never affects stdout. Returns the server for
// chaining at construction. A nil w silences diagnostics.
func (s *Server) WithLogWriter(w io.Writer) *Server {
	if w == nil {
		w = io.Discard
	}
	s.log = log.New(w, "runecho-mcp: ", log.LstdFlags)
	return s
}

// logf writes one diagnostic line if a logger is configured. Safe on a nil
// logger so a zero-value Server (constructed without NewServer) stays usable.
func (s *Server) logf(format string, args ...any) {
	if s.log != nil {
		s.log.Printf(format, args...)
	}
}

// Register adds a tool. Registration order is the tools/list order.
func (s *Server) Register(t Tool) {
	if _, dup := s.tools[t.Name]; !dup {
		s.order = append(s.order, t.Name)
	}
	s.tools[t.Name] = t
}

// maxRequestBytes bounds a single JSON-RPC request frame. A larger frame is
// answered with one error and then dropped — an oversized (or malformed-huge)
// message must never take the oracle down or wedge the stream.
const maxRequestBytes = 10 * 1024 * 1024

// Serve reads newline-delimited JSON-RPC requests from in and writes responses
// to out until EOF. Notifications (no id) are processed without a reply. The
// loop is resilient: oversized frames, parse errors, and tool panics are all
// reported and serving continues.
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, 64*1024)
	enc := json.NewEncoder(out)

	for {
		line, tooLong, err := readFrame(r, maxRequestBytes)

		switch {
		case tooLong:
			s.logf("dropped oversized request frame (> %d bytes)", maxRequestBytes)
			_ = enc.Encode(errFrame(-32600, "request too large"))
		case len(bytes.TrimSpace(line)) == 0:
			// blank line (or clean EOF) — nothing to do
		default:
			var req request
			if e := json.Unmarshal(line, &req); e != nil {
				s.logf("request parse error: %v", e)
				_ = enc.Encode(errFrame(-32700, "parse error"))
				break
			}
			resp, reply := s.handle(req)
			if reply {
				if e := enc.Encode(resp); e != nil {
					return fmt.Errorf("write response: %w", e)
				}
			}
		}

		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

// readFrame reads one newline-delimited frame. If the frame exceeds max bytes it
// is discarded up to the next newline and tooLong is reported, so a giant line
// never overflows memory or kills the loop. The returned err is io.EOF when the
// stream ended (line may still hold a final, newline-less frame).
func readFrame(r *bufio.Reader, max int) (line []byte, tooLong bool, err error) {
	var buf []byte
	for {
		chunk, e := r.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(chunk) > max {
				tooLong = true
				buf = nil // stop accumulating; we won't parse an oversized frame
			} else {
				buf = append(buf, chunk...) // copy before the next ReadSlice reuses the buffer
			}
		}
		if e == bufio.ErrBufferFull {
			continue // line longer than the reader buffer; keep draining to '\n'
		}
		return buf, tooLong, e
	}
}

// errFrame builds an id-less JSON-RPC error response (used before a request id
// is known: parse errors and oversized frames).
func errFrame(code int, msg string) response {
	return response{JSONRPC: "2.0", ID: json.RawMessage("null"),
		Error: &rpcError{Code: code, Message: msg}}
}

// handle dispatches one request. The bool is false for notifications (no reply).
func (s *Server) handle(req request) (response, bool) {
	isNotification := len(req.ID) == 0
	// JSON-RPC 2.0 requires "jsonrpc":"2.0". Be lenient on an omitted field
	// (minimal clients), but reject a present-and-wrong version on a request so
	// a non-2.0 peer fails loudly instead of being silently misinterpreted.
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if isNotification {
			return response{}, false
		}
		return s.errResp(req.ID, -32600, "invalid Request: jsonrpc must be \"2.0\""), true
	}
	// A request carrying the 2026-07-28 envelope is answered in that era
	// (modern.go). A notification needs no answer in either era, so it keeps the
	// path below.
	if !isNotification {
		if modern, refusal := envelope(req.Params); modern {
			return s.handleModern(req, refusal), true
		}
	}
	switch req.Method {
	case "initialize":
		return s.ok(req.ID, s.initResult(req.Params)), !isNotification
	case "notifications/initialized", "notifications/cancelled":
		return response{}, false
	case "ping":
		return s.ok(req.ID, map[string]any{}), !isNotification
	case "tools/list":
		return s.ok(req.ID, s.listTools()), !isNotification
	case "tools/call":
		if isNotification {
			return response{}, false
		}
		return s.callTool(req.ID, req.Params)
	default:
		if isNotification {
			return response{}, false
		}
		return s.errResp(req.ID, -32601, "method not found: "+req.Method), true
	}
}

func (s *Server) initResult(params json.RawMessage) map[string]any {
	ver := DefaultProtocolVersion
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 {
		// Echo the client's requested version ONLY if we actually speak it;
		// otherwise advertise our default. Blindly echoing would falsely claim
		// support for a version we don't implement.
		if err := json.Unmarshal(params, &p); err == nil && supportedProtocolVersions[p.ProtocolVersion] {
			ver = p.ProtocolVersion
		}
	}
	return map[string]any{
		"protocolVersion": ver,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": s.name, "version": s.version},
	}
}

func (s *Server) listTools() map[string]any {
	tools := make([]map[string]any, 0, len(s.order))
	for _, name := range s.order {
		t := s.tools[name]
		schema := t.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		entry := map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": schema,
		}
		if t.Annotations != nil {
			entry["annotations"] = t.Annotations
		}
		tools = append(tools, entry)
	}
	return map[string]any{"tools": tools}
}

func (s *Server) callTool(id, params json.RawMessage) (response, bool) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return s.errResp(id, -32602, "invalid params"), true
	}
	t, ok := s.tools[p.Name]
	if !ok {
		return s.errResp(id, -32602, "unknown tool: "+p.Name), true
	}
	text, err := s.invoke(t, p.Arguments)
	if err != nil {
		// Tool-level failure: MCP convention is a result with isError=true so the
		// model sees the message, not a JSON-RPC transport error.
		return s.ok(id, toolResult(err.Error(), true)), true
	}
	return s.ok(id, toolResult(text, false)), true
}

// invoke runs a tool handler, converting a panic into an error. The serve loop
// has no other recovery, so one misbehaving tool must not crash the oracle. A
// recovered panic is logged to the operator sink (the client only sees a terse
// isError string) so a crashing tool is diagnosable server-side.
func (s *Server) invoke(t Tool, args json.RawMessage) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("tool %q panicked: %v", t.Name, r)
			s.logf("recovered panic in tool %q: %v", t.Name, r)
		}
	}()
	return t.Handler(args)
}

// ToolResult is the MCP tools/call result shape (#365). Typed rather than a
// map[string]any so the content item's fields and the isError flag cannot be
// misspelled or mistyped at a call site; the bytes on the wire are unchanged —
// isError is omitted on success, exactly as the map omitted the key.
type ToolResult struct {
	Content []ToolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// ToolContent is one content item. Only text is ever produced.
type ToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func toolResult(text string, isErr bool) ToolResult {
	return ToolResult{Content: []ToolContent{{Type: "text", Text: text}}, IsError: isErr}
}

func (s *Server) ok(id json.RawMessage, result any) response {
	return response{JSONRPC: "2.0", ID: id, Result: result}
}

func (s *Server) errResp(id json.RawMessage, code int, msg string) response {
	return response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}
