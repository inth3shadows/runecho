package mcp

// MCP 2026-07-28 alongside the 2025 handshake.
//
// A 2026-07-28 client never sends `initialize`. It opens with `server/discover`
// and puts three envelope keys in every request's `params._meta`: the protocol
// version, its capabilities and (optionally) its clientInfo. This server decides
// the era per request, from the protocolVersion key alone: a request carrying it
// is answered the 2026-07-28 way, and anything else (including every request a
// 2025 client sends, and a `_meta` holding only a progressToken) takes the
// unchanged 2025 path, byte for byte.
//
// The modern answers follow the Python `mcp` 2.3.0 server, probed frame by frame
// (testdata/reference-mcp-2.3.0/), with one difference: that server decides the
// era per connection and refuses an envelope on a connection that began with
// `initialize`, while this one, which keeps no per-connection state, serves it.

import (
	"bytes"
	"encoding/json"
	"strings"
)

// ModernProtocolVersion is the one 2026-era revision this server speaks. It is
// deliberately not in supportedProtocolVersions: that set governs what
// `initialize` echoes, and `initialize` keeps answering in the 2025 era.
const ModernProtocolVersion = "2026-07-28"

const (
	metaPrefix         = "io.modelcontextprotocol/"
	metaVersion        = metaPrefix + "protocolVersion"
	metaCapabilities   = metaPrefix + "clientCapabilities"
	metaServerInfo     = metaPrefix + "serverInfo"
	codeUnsupportedVer = -32022
)

// modernMethods are the requests a 2026-07-28 client may send this server.
// Everything else (`initialize`, `ping`, `subscriptions/listen`, …) is -32601 in
// that era, as in the reference.
var modernMethods = map[string]bool{
	"server/discover": true,
	"tools/list":      true,
	"tools/call":      true,
}

// envelope reports whether req carries the 2026-07-28 request envelope, and if
// so the error that refuses it (nil when it is well formed and for a version
// this server speaks).
func envelope(params json.RawMessage) (modern bool, refusal *rpcError) {
	// Every request passes through here. JSON can spell "_meta" only literally
	// or with a \u escape, so most requests are settled by two byte searches;
	// the rest are scanned in place, decoding or copying no value but `_meta`,
	// however large a tools/call's arguments are (#575).
	if !bytes.Contains(params, []byte("_meta")) && !bytes.Contains(params, []byte(`\u`)) {
		return false, nil
	}
	rawMeta, found := topLevelValue(params, "_meta")
	if !found {
		return false, nil // no params object, or no `_meta` key: the 2025 era
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(rawMeta, &meta) != nil || meta == nil {
		return false, nil // no `_meta` object: the 2025 era
	}
	raw, ok := meta[metaVersion]
	if !ok {
		return false, nil
	}
	if _, ok := meta[metaCapabilities]; !ok {
		return true, &rpcError{Code: -32602, Message: "params._meta is missing the required envelope key(s): " + metaCapabilities}
	}
	var ver string
	// `null` unmarshals into a string as "", so check the token itself.
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte(`"`)) || json.Unmarshal(raw, &ver) != nil {
		return true, &rpcError{Code: -32602, Message: "the protocol-version envelope value must be a string"}
	}
	if ver != ModernProtocolVersion {
		return true, &rpcError{Code: codeUnsupportedVer, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": []string{ModernProtocolVersion}, "requested": ver}}
	}
	return true, nil
}

// handleModern answers one request that carries the envelope. req is a request
// (has an id); notifications never reach here.
func (s *Server) handleModern(req request, refusal *rpcError) response {
	if refusal != nil {
		return response{JSONRPC: "2.0", ID: req.ID, Error: refusal}
	}
	if !modernMethods[req.Method] {
		// The reference's wording, with the method in data (the 2025 path keeps
		// its own "method not found: <m>").
		return response{JSONRPC: "2.0", ID: req.ID,
			Error: &rpcError{Code: -32601, Message: "Method not found", Data: req.Method}}
	}
	switch req.Method {
	case "server/discover":
		return s.ok(req.ID, s.discoverResult())
	case "tools/list":
		res := s.listTools()
		res["resultType"] = "complete"
		res["ttlMs"] = 0
		res["cacheScope"] = "private"
		res["_meta"] = s.serverInfoMeta()
		return s.ok(req.ID, res)
	default: // tools/call
		resp, _ := s.callTool(req.ID, req.Params)
		if tr, ok := resp.Result.(ToolResult); ok {
			resp.Result = modernToolResult{ToolResult: tr, ResultType: "complete", Meta: s.serverInfoMeta()}
		}
		return resp
	}
}

// discoverResult is the `server/discover` answer. ttlMs 0 and cacheScope
// "private" match the reference; there is no `instructions`, as `initialize`
// has none, and no listChanged, as the tool list only changes with the binary.
func (s *Server) discoverResult() map[string]any {
	return map[string]any{
		"supportedVersions": []string{ModernProtocolVersion},
		"capabilities":      map[string]any{"tools": map[string]any{}},
		"ttlMs":             0,
		"cacheScope":        "private",
		"resultType":        "complete",
		"_meta":             s.serverInfoMeta(),
	}
}

func (s *Server) serverInfoMeta() map[string]any {
	return map[string]any{metaServerInfo: map[string]any{"name": s.name, "version": s.version}}
}

// modernToolResult is a tools/call result in the 2026-07-28 era: the 2025 shape
// (ToolResult, unchanged) plus resultType and the server's `_meta`.
type modernToolResult struct {
	ToolResult
	ResultType string         `json:"resultType"`
	Meta       map[string]any `json:"_meta"`
}

// topLevelValue returns the raw value of key in the JSON object b, matching the
// key exactly (after unescaping) and taking the last one when it repeats, as
// encoding/json does for a map. found is false when b is not an object or has
// no such key. It never decodes another value. b must already be valid JSON
// (the serve loop has decoded the whole frame before any of this runs): on
// other input it never panics or loops, but its answer means nothing.
func topLevelValue(b []byte, key string) (raw []byte, found bool) {
	i := skipSpace(b, 0)
	if i >= len(b) || b[i] != '{' {
		return nil, false
	}
	i = skipSpace(b, i+1)
	if i < len(b) && b[i] == '}' {
		return nil, false
	}
	for i < len(b) {
		ks := i
		ke := skipString(b, i)
		if ke < 0 {
			return nil, false
		}
		match := false
		if inner := b[ks+1 : ke-1]; bytes.IndexByte(inner, '\\') < 0 {
			match = string(inner) == key // no allocation: the compiler elides the copy
		} else {
			var k string
			match = json.Unmarshal(b[ks:ke], &k) == nil && k == key
		}
		i = skipSpace(b, ke)
		if i >= len(b) || b[i] != ':' {
			return nil, false
		}
		vs := skipSpace(b, i+1)
		ve := skipValue(b, vs)
		if ve < 0 {
			return nil, false
		}
		if match {
			raw, found = b[vs:ve], true
		}
		i = skipSpace(b, ve)
		if i >= len(b) {
			return nil, false
		}
		switch b[i] {
		case ',':
			i = skipSpace(b, i+1)
		case '}':
			return raw, found
		default:
			return nil, false
		}
	}
	return nil, false
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// skipString returns the index just past the string starting at b[i], or -1.
func skipString(b []byte, i int) int {
	if i >= len(b) || b[i] != '"' {
		return -1
	}
	for j := i + 1; j < len(b); j++ {
		switch b[j] {
		case '\\':
			j++ // the escaped byte (a \u's hex digits are plain bytes)
		case '"':
			return j + 1
		}
	}
	return -1
}

// skipValue returns the index just past the value starting at b[i], or -1.
func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return -1
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(b); j++ {
			switch b[j] {
			case '"':
				e := skipString(b, j)
				if e < 0 {
					return -1
				}
				j = e - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return j + 1
				}
			}
		}
		return -1
	default: // number, true, false, null
		j := i
		for j < len(b) && !strings.ContainsRune(",}] \t\n\r", rune(b[j])) {
			j++
		}
		if j == i {
			return -1
		}
		return j
	}
}
