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
	// Every request passes through here, so skip the decode when the key cannot
	// be there: JSON can spell "_meta" only literally or with a \u escape.
	if !bytes.Contains(params, []byte("_meta")) && !bytes.Contains(params, []byte(`\u`)) {
		return false, nil
	}
	// Maps, not a struct: a struct tag matches "_META" too, and merges a
	// repeated key instead of keeping the last one, as the reference does.
	var top map[string]json.RawMessage
	if json.Unmarshal(params, &top) != nil {
		return false, nil // params is not an object: the 2025 era
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(top["_meta"], &meta) != nil || meta == nil {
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
