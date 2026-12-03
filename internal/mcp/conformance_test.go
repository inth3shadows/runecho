package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The 2025 frames must not move a byte. initialize, ping and the 2026-asks-
// initialize fallback are compared with the installed v0.91.1 binary's own
// output (testdata/legacy-v0.91.1, captured before any 2026-07-28 code existed).
// tools/list uses two stub tools rather than the oracle's six, so rewording a
// tool description does not touch this test; the first one's description pins
// how strings are escaped (a quote, non-ASCII, and the HTML characters); its expected frames pass on master
// at 195f217 (v0.91.1) as written, so they are that serializer's bytes.
func TestLegacyFramesByteIdenticalToV0911(t *testing.T) {
	s := NewServer("runecho", "v0.91.1").WithLogWriter(nil)
	noop := func(json.RawMessage) (string, error) { return "", nil }
	s.Register(Tool{Name: "t", Description: `d "q" → <&>`, Annotations: oracleAnnotations, Handler: noop,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"repo": map[string]any{"type": "string"}}}})
	s.Register(Tool{Name: "u", Description: "e", Handler: noop})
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
	golden := func(n string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "legacy-v0.91.1", n+".json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	list := func(id int) string {
		return `{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"result":{"tools":[` +
			`{"annotations":{"idempotentHint":true,"openWorldHint":false,"readOnlyHint":true},"description":"d \"q\" → \u003c\u0026\u003e","inputSchema":{"properties":{"repo":{"type":"string"}},"type":"object"},"name":"t"},` +
			`{"description":"e","inputSchema":{"properties":{},"type":"object"},"name":"u"}]}}` + "\n"
	}
	want := []struct{ name, frame string }{
		{"initialize", golden("legacy_initialize")},
		{"tools/list", list(2)},
		{"ping", golden("legacy_ping")},
		{"initialize asking 2026-07-28", golden("initialize_2026_falls_back")},
		{"tools/list with a progressToken", list(5)},
	}
	if len(got) != len(want)+1 { // SplitAfter leaves a trailing ""
		t.Fatalf("got %d frames, want %d:\n%s", len(got)-1, len(want), out.String())
	}
	for i, w := range want {
		if got[i] != w.frame {
			t.Errorf("%s changed:\n got  %s\n want %s", w.name, got[i], w.frame)
		}
	}
}

// one drives a single request and returns its one response, failing cleanly
// (not panicking) on anything else.
func one(t *testing.T, line string) map[string]any {
	t.Helper()
	r := drive(t, line)
	if len(r) != 1 {
		t.Fatalf("want 1 response to %s, got %d: %v", line, len(r), r)
	}
	return r[0]
}

func resultOf(t *testing.T, r map[string]any) map[string]any {
	t.Helper()
	res, ok := r["result"].(map[string]any)
	if !ok {
		t.Fatalf("want a result, got %v", r)
	}
	return res
}

func errorOf(t *testing.T, r map[string]any) map[string]any {
	t.Helper()
	e, ok := r["error"].(map[string]any)
	if !ok {
		t.Fatalf("want an error, got %v", r)
	}
	return e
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
// captured from a one-tool reference server). Errors must match in code,
// message and data, except discover_no_meta: without the envelope it takes the
// 2025 path, which keeps its own wording ("method not found: <m>"). Results may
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
		{"discover_no_meta", "server/discover", map[string]any{}}, // the 2025 path: its own wording
		{"modern_tools_list", "tools/list", map[string]any{"_meta": modernMeta}},
		{"modern_tools_call", "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"text": "hi"}, "_meta": modernMeta}},
		{"modern_missing_caps", "tools/list", map[string]any{"_meta": metaWith(nil, metaCapabilities)}},
		{"modern_bad_version", "tools/list", map[string]any{"_meta": metaWith(map[string]any{metaVersion: "2099-01-01"}, "")}},
		{"modern_legacy_version", "tools/list", map[string]any{"_meta": metaWith(map[string]any{metaVersion: "2025-06-18"}, "")}},
		{"modern_version_not_string", "tools/list", map[string]any{"_meta": metaWith(map[string]any{metaVersion: 5}, "")}},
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
			r := one(t, frame(t, 1, c.method, c.params))
			if refErr, ok := ref["error"].(map[string]any); ok {
				e := errorOf(t, r)
				if e["code"] != refErr["code"] {
					t.Errorf("code %v, reference %v", e["code"], refErr["code"])
				}
				if c.name != "discover_no_meta" {
					if e["message"] != refErr["message"] {
						t.Errorf("message %q, reference %q", e["message"], refErr["message"])
					}
					if !reflect.DeepEqual(e["data"], refErr["data"]) {
						t.Errorf("data %v, reference %v", e["data"], refErr["data"])
					}
				}
				return
			}
			res := resultOf(t, r)
			refRes, ok := ref["result"].(map[string]any)
			if !ok {
				t.Fatalf("reference %s has neither an error nor a result object: %v", c.name, ref)
			}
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
		`null`,
	} {
		res := resultOf(t, one(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":`+meta+`}}`))
		if _, modern := res["resultType"]; modern {
			t.Errorf("_meta %s was treated as 2026-07-28: %v", meta, keys(res))
		}
	}
	if res := resultOf(t, one(t, `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{"progressToken":1}}}`)); len(res) != 0 {
		t.Errorf("2025 ping with a progressToken: %v", res)
	}
}

// Only a key spelled exactly `_meta` carries the envelope, and a repeated key
// counts once, the last one, as in the reference's JSON parser (#574 review).
func TestMetaKeyIsExactAndLastWins(t *testing.T) {
	valid := `{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	req := func(params string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":` + params + `}`
	}
	for _, c := range []struct {
		name, params string
		modern       bool
	}{
		{"upper case _META", `{"_META":` + valid + `}`, false},
		{"mixed case _Meta", `{"_Meta":` + valid + `}`, false},
		{"_Meta beside a valid _meta", `{"_meta":` + valid + `,"_Meta":{"io.modelcontextprotocol/protocolVersion":"2099"}}`, true},
		{"repeated _meta, last empty", `{"_meta":` + valid + `,"_meta":{}}`, false},
		{"repeated _meta, last valid", `{"_meta":{},"_meta":` + valid + `}`, true},
		{"escaped key", `{"\u005fmeta":` + valid + `}`, true},
	} {
		res := resultOf(t, one(t, req(c.params)))
		if _, modern := res["resultType"]; modern != c.modern {
			t.Errorf("%s: modern = %v, want %v (%v)", c.name, modern, c.modern, keys(res))
		}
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
	if len(r) != 4 {
		t.Fatalf("want 4 responses, got %d: %v", len(r), r)
	}
	if _, ok := resultOf(t, r[1])["resultType"]; !ok {
		t.Errorf("modern tools/list after initialize: %v", r[1])
	}
	if _, ok := resultOf(t, r[2])["resultType"]; ok {
		t.Errorf("2025 tools/list got 2026 keys: %v", r[2])
	}
	if res := resultOf(t, r[3]); len(res) != 0 {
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
		r := one(t, frame(t, 1, "tools/list", map[string]any{"_meta": c.meta}))
		if c.code == 0 {
			resultOf(t, r)
			continue
		}
		if e := errorOf(t, r); e["code"] != c.code {
			t.Errorf("%s: want error %v, got %v", c.name, c.code, r)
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
	res := resultOf(t, one(t, frame(t, 1, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"fail": true}, "_meta": modernMeta})))
	if res["isError"] != true || res["resultType"] != "complete" {
		t.Errorf("modern tool failure: %v", res)
	}
	// An unknown tool stays a JSON-RPC error.
	if e := errorOf(t, one(t, frame(t, 1, "tools/call", map[string]any{"name": "nope", "_meta": modernMeta}))); e["code"] != float64(-32602) {
		t.Errorf("modern unknown tool: %v", e)
	}
}
