package mcp

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// topLevelValue must agree with encoding/json's own map decode on every valid
// JSON input (exact key, last repeat wins, escapes unescaped), and must never
// panic on invalid input. The seeds run as a normal test; `go test -fuzz
// FuzzTopLevelValue ./internal/mcp/` explores further.
func FuzzTopLevelValue(f *testing.F) {
	for _, s := range []string{
		`{}`, `[]`, `null`, `"x"`, `5`, ``, `{`, `{"_meta"`, `{"_meta":}`,
		`{"_meta":{"a":1}}`, `{"_META":{}}`, `{"_meta":1,"_meta":2}`,
		`{"_meta":[1,{"]":"}"}]}`, `{"a":"\"_meta\":1","_meta":null}`,
		`{"arguments":{"_meta":{"x":1}},"name":"t"}`, ` { "_meta" : true , "b" : -1.5e3 } `,
		`{"a":"\\","_meta":"\\\""}`, `{"_meta":{}}x`, `{"a":1 "_meta":2}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		raw, found := topLevelValue(b, "_meta") // must not panic
		if !json.Valid(b) {
			return
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil || m == nil {
			if found {
				t.Fatalf("%q is not an object, but found _meta = %q", b, raw)
			}
			return
		}
		want, ok := m["_meta"]
		if found != ok || !bytes.Equal(raw, want) {
			t.Fatalf("%q: got (%q, %v), encoding/json says (%q, %v)", b, raw, found, want, ok)
		}
	})
}

// The point of #575: finding `_meta` costs no allocation, even when a large
// tools/call carries \u escapes that defeated the old byte pre-check.
func TestEnvelopeLookupDoesNotAllocate(t *testing.T) {
	// A JSON \u escape, as a Python client writes non-ASCII (ensure_ascii).
	big := strings.Repeat("caf\\u00e9 <&> ", 50000)
	params := []byte(`{"name":"structure","arguments":{"repo":"x","note":"` + big + `"}}`)
	allocs := testing.AllocsPerRun(20, func() {
		if modern, _ := envelope(params); modern {
			t.Fatal("params without _meta judged modern")
		}
	})
	if allocs != 0 {
		t.Errorf("envelope allocated %.0f times on a %d-byte params without _meta", allocs, len(params))
	}
}
