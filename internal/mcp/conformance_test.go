package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// The 2025 frames must not move a byte. The goldens are the installed v0.91.1
// binary's own output for these requests, captured before any 2026-07-28 code
// existed (handshake and list methods only, from an empty directory).
func TestLegacyFramesByteIdenticalToV0911(t *testing.T) {
	s := NewServer("runecho", "v0.91.1").WithLogWriter(nil)
	NewOracle(nil, "").Register(s)
	in := strings.Join([]string{
		`{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "p", "version": "0"}}}`,
		`{"jsonrpc": "2.0", "method": "notifications/initialized"}`,
		`{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}`,
		`{"jsonrpc": "2.0", "id": 3, "method": "ping"}`,
		`{"jsonrpc": "2.0", "id": 4, "method": "initialize", "params": {"protocolVersion": "2026-07-28", "capabilities": {}}}`,
		`{"jsonrpc": "2.0", "id": 5, "method": "tools/list", "params": {"_meta": {"progressToken": 7}}}`,
	}, "\n") + "\n"
	var out strings.Builder
	if err := s.Serve(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	got := strings.SplitAfter(out.String(), "\n")
	names := []string{"legacy_initialize", "legacy_tools_list", "legacy_ping",
		"initialize_2026_falls_back", "legacy_tools_list_progress_meta"}
	if len(got) != len(names)+1 { // SplitAfter leaves a trailing ""
		t.Fatalf("got %d frames, want %d:\n%s", len(got)-1, len(names), out.String())
	}
	for i, n := range names {
		want, err := os.ReadFile(filepath.Join("testdata", "legacy-v0.91.1", n+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if got[i] != string(want) {
			t.Errorf("%s changed:\n got  %s\n want %s", n, got[i], want)
		}
	}
}

var modernMeta = map[string]any{
	"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
	"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "probe", "version": "0"},
}

func metaWith(set map[string]any, drop string) map[string]any {
	m := map[string]any{}
	for k, v := range modernMeta {
		if k != drop {
			m[k] = v
		}
	}
	for k, v := range set {
		m[k] = v
	}
	return m
}

func frame(t *testing.T, id int, method string, params map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Each 2026-07-28 case is sent to this server and compared with what the Python
// `mcp` 2.3.0 server answered to the same request (testdata/reference-mcp-2.3.0,
// captured from a one-tool reference server). Errors must match in code, and
// in message and data where the reference's are not tool-specific. Results may
// leave out a reference key only where the 2025 shape already did (isError on
// success, structuredContent, which runecho has never sent); every protocol key
// must be there with the reference's value.
func TestModernMatchesPythonReference(t *testing.T) {
	cases := []struct {
		name   string
		method string
		params map[string]any
	}{
		{"discover", "server/discover", map[string]any{"_meta": modernMeta}},
		{"discover_no_meta", "server/discover", map[string]any{}},
		{"modern_tools_list", "tools/list", map[string]any{"_meta": modernMeta}},
		{"modern_tools_call", "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"text": "hi"}, "_meta": modernMeta}},
		{"modern_missing_caps", "tools/list", map[string]any{"_meta": metaWith(nil, metaCapabilities)}},
		{"modern_bad_version", "tools/list", map[string]any{"_meta": metaWith(map[string]any{metaVersion: "2099-01-01"}, "")}},
		{"modern_legacy_version", "tools/list", map[string]any{"_meta": metaWith(map[string]any{metaVersion: "2025-06-18"}, "")}},
		{"modern_ping", "ping", map[string]any{"_meta": modernMeta}},
		{"modern_unknown", "nope/x", map[string]any{"_meta": modernMeta}},
	}
	protocolKeys := []string{"resultType", "ttlMs", "cacheScope", "supportedVersions"}
	allowedMissing := map[string]bool{"isError": true, "structuredContent": true}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "reference-mcp-2.3.0", c.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var ref map[string]any
			if err := json.Unmarshal(raw, &ref); err != nil {
				t.Fatal(err)
			}
			got := drive(t, frame(t, 1, c.method, c.params))
			if len(got) != 1 {
				t.Fatalf("want 1 response, got %d", len(got))
			}
			r := got[0]
			if refErr, ok := ref["error"].(map[string]any); ok {
				e, ok := r["error"].(map[string]any)
				if !ok {
					t.Fatalf("want an error like %v, got %v", refErr, r)
				}
				if e["code"] != refErr["code"] {
					t.Errorf("code %v, reference %v", e["code"], refErr["code"])
				}
				if refErr["code"] != float64(-32601) { // -32601's wording is free; the rest must match
					if e["message"] != refErr["message"] {
						t.Errorf("message %q, reference %q", e["message"], refErr["message"])
					}
					if !reflect.DeepEqual(e["data"], refErr["data"]) {
						t.Errorf("data %v, reference %v", e["data"], refErr["data"])
					}
				}
				return
			}
			res, ok := r["result"].(map[string]any)
			if !ok {
				t.Fatalf("want a result, got %v", r)
			}
			refRes := ref["result"].(map[string]any)
			for _, k := range keys(refRes) {
				if _, ok := res[k]; !ok && !allowedMissing[k] {
					t.Errorf("result lacks %q (reference keys %v, ours %v)", k, keys(refRes), keys(res))
				}
			}
			for _, k := range keys(res) {
				if _, ok := refRes[k]; !ok {
					t.Errorf("result has %q, which the reference does not send", k)
				}
			}
			for _, k := range protocolKeys {
				if v, ok := refRes[k]; ok && !reflect.DeepEqual(res[k], v) {
					t.Errorf("%s = %v, reference %v", k, res[k], v)
				}
			}
			meta, _ := res["_meta"].(map[string]any)
			info, _ := meta[metaServerInfo].(map[string]any)
			if info["name"] != "test" || info["version"] != "9.9" {
				t.Errorf("_meta serverInfo = %v", meta)
			}
		})
	}
}

// The era is decided by the protocolVersion key, not by `_meta` being there:
// a 2025 request with other `_meta` keys (a progressToken, a reserved key of
// another kind) stays on the 2025 path.
func TestOtherMetaKeysStayLegacy(t *testing.T) {
	for _, meta := range []string{
		`{"progressToken":7}`,
		`{"io.modelcontextprotocol/clientCapabilities":{}}`,
		`[]`,
		`"x"`,
	} {
		r := drive(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":`+meta+`}}`)
		res, ok := r[0]["result"].(map[string]any)
		if !ok {
			t.Fatalf("_meta %s: want a result, got %v", meta, r[0])
		}
		if _, modern := res["resultType"]; modern {
			t.Errorf("_meta %s was treated as 2026-07-28: %v", meta, keys(res))
		}
	}
	r := drive(t, `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{"progressToken":1}}}`)
	if res, ok := r[0]["result"].(map[string]any); !ok || len(res) != 0 {
		t.Errorf("2025 ping with a progressToken: %v", r[0])
	}
}

// Within one connection each request is judged on its own: a 2025 client and a
// 2026 one can follow each other without either seeing the other's shapes.
func TestEraIsPerRequest(t *testing.T) {
	r := drive(t,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		frame(t, 2, "tools/list", map[string]any{"_meta": modernMeta}),
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
	)
	if _, ok := r[1]["result"].(map[string]any)["resultType"]; !ok {
		t.Errorf("modern tools/list after initialize: %v", r[1])
	}
	if _, ok := r[2]["result"].(map[string]any)["resultType"]; ok {
		t.Errorf("2025 tools/list got 2026 keys: %v", r[2])
	}
	if res, ok := r[3]["result"].(map[string]any); !ok || len(res) != 0 {
		t.Errorf("2025 ping: %v", r[3])
	}
}

func TestModernEnvelopeEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		meta map[string]any
		code float64
	}{
		{"version not a string", metaWith(map[string]any{metaVersion: 20260728}, ""), -32602},
		{"version null", metaWith(map[string]any{metaVersion: nil}, ""), -32602},
		{"no clientInfo is fine", metaWith(nil, metaPrefix+"clientInfo"), 0},
	}
	for _, c := range cases {
		r := drive(t, frame(t, 1, "tools/list", map[string]any{"_meta": c.meta}))
		if c.code == 0 {
			if _, ok := r[0]["result"]; !ok {
				t.Errorf("%s: want a result, got %v", c.name, r[0])
			}
			continue
		}
		e, ok := r[0]["error"].(map[string]any)
		if !ok || e["code"] != c.code {
			t.Errorf("%s: want error %v, got %v", c.name, c.code, r[0])
		}
	}
	// A notification carrying the envelope gets no reply, in either era.
	r := drive(t,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1,"_meta":{"io.modelcontextprotocol/protocolVersion":"2099-01-01"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(r) != 1 {
		t.Errorf("a notification with an envelope was answered: %v", r)
	}
	// A tool-level failure stays an isError result, now with the 2026 keys.
	r = drive(t, frame(t, 1, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"fail": true}, "_meta": modernMeta}))
	res, ok := r[0]["result"].(map[string]any)
	if !ok || res["isError"] != true || res["resultType"] != "complete" {
		t.Errorf("modern tool failure: %v", r[0])
	}
	// An unknown tool stays a JSON-RPC error.
	r = drive(t, frame(t, 1, "tools/call", map[string]any{"name": "nope", "_meta": modernMeta}))
	if e, ok := r[0]["error"].(map[string]any); !ok || e["code"] != float64(-32602) {
		t.Errorf("modern unknown tool: %v", r[0])
	}
}
