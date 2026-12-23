package guard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"slices"
	"strings"
	"testing"
)

func runTS(src ...string) []string { return runPath("a.ts", src...) }

func runPath(path string, src ...string) []string {
	return violationSymbols(Run(map[string]struct{}{}, "", []FileDiff{{Path: path, AddedLines: lines(src...)}}))
}

// TestRun_JSPlatformGlobals_NotFlagged is the #581 repro: names every TypeScript
// or browser project has without an import.
func TestRun_JSPlatformGlobals_NotFlagged(t *testing.T) {
	got := runTS(
		"let t: NodeJS.Timeout",
		"let r: DOMRect",
		"let k: KeyboardEvent",
		"let h: HTMLElement",
		"let p: RTCPeerConnection",
		"let s: AbortSignal",
		"let q: NaN",
		"let i: CanvasImageSource", // a type alias, no run-time value
		"setImmediate(() => {})",
		"requestAnimationFrame(() => {})",
		"const o = new PerformanceObserver(() => {})",
	)
	if len(got) != 0 {
		t.Errorf("platform globals must not be flagged, got %v", got)
	}
}

// The list must not hide invented names: those near a real one, names a project
// is likely to have meant as its own, and uses of a type as a value.
func TestRun_JSPlatformGlobals_StillFlagged(t *testing.T) {
	for name, src := range map[string]string{
		"requestAnimationFrames": "requestAnimationFrames(() => {})",
		"DOMRectangle":           "let r: DOMRectangle",
		"open":                   "open('x')",
		"find":                   "find('x')",
		"moveTo":                 "moveTo(1, 2)",
		"scrollTo":               "scrollTo(0, 0)",
		"toString":               "toString()",
		"CanvasImageSource":      "CanvasImageSource()",
		"reportError":            "reportError(e)",
		"dispatchEvent":          "dispatchEvent(e)",
		"postMessage":            "postMessage(e)",
		"getSelection":           "getSelection()",
		"Comment":                "const c = new Comment(1)",
		"Plugin":                 "Plugin({})",
		"Report":                 "new Report()",
		"Transformer":            "const cfg = { transformer: Transformer<'x'>(a) }",
		"Algorithm":              "const x = ok ? value : Algorithm",
		"Node":                   "const o = { root: Node }",
		"Highlight":              "const x = ok ? value : Highlight",
		"StorageManager":         "new StorageManager()",
		"PaymentRequest":         "const o = { req: PaymentRequest }",
	} {
		if got := runTS(src); !slices.Contains(got, name) {
			t.Errorf("%s: want %s flagged, got %v", src, name, got)
		}
	}
	// A type used first and called later is still a call to a type.
	if got := runTS("let c: CanvasImageSource", "CanvasImageSource()"); !slices.Contains(got, "CanvasImageSource") {
		t.Errorf("annotation then call: want CanvasImageSource flagged, got %v", got)
	}
	// Plain JavaScript has no annotations: `key: Name` there is a value.
	for _, path := range []string{"a.js", "a.jsx", "a.mjs", "a.cjs"} {
		if got := runPath(path, "const o = { target: CanvasImageSource }"); !slices.Contains(got, "CanvasImageSource") {
			t.Errorf("%s: want CanvasImageSource flagged, got %v", path, got)
		}
	}
	// Apps Script has neither the browser's globals nor Node's.
	if got := runPath("Code.gs", "setImmediate(f)", "requestAnimationFrame(f)"); len(got) != 2 {
		t.Errorf("Code.gs: want both names flagged, got %v", got)
	}
	// The names are JavaScript's only.
	for path, src := range map[string]string{"a.py": "DOMRect()", "a.go": "\tDOMRect()"} {
		v := Run(map[string]struct{}{}, "", []FileDiff{{Path: path, AddedLines: lines(src)}})
		if !slices.Contains(violationSymbols(v), "DOMRect") {
			t.Errorf("%s: want DOMRect flagged, got %v", path, violationSymbols(v))
		}
	}
}

// A project may define its own Comment or Node. References to it must stay in the
// index (the deleted-function check reads them), and calls to it must keep their
// argument-count check, so neither path may treat platform names as built-ins.
func TestJSPlatformGlobals_OnlyAffectUnknownNames(t *testing.T) {
	var got []string
	for _, r := range ExtractRefs(LangJS, lines("Comment(1)", "let n: DOMRect")) {
		got = append(got, r.Name)
	}
	if !slices.Contains(got, "Comment") || !slices.Contains(got, "DOMRect") {
		t.Errorf("extraction must keep platform names, got %v", got)
	}
	if _, ok := callshapeBuiltinsFor(LangJS)["Comment"]; ok {
		t.Error("Comment must keep its argument-count check")
	}
}

func TestJSPlatformGlobals_Generated(t *testing.T) {
	sum := sha256.Sum256([]byte(jsPlatformValueNames + "\n--\n" + jsPlatformTypeNames))
	if hex.EncodeToString(sum[:]) != jsPlatformSum {
		t.Error("jsplatform_gen.go was edited by hand; change gen/jsplatform.cjs and regenerate")
	}
	gen, err := os.ReadFile("gen/jsplatform.cjs")
	if err != nil {
		t.Fatal(err)
	}
	genSum := sha256.Sum256(bytes.ReplaceAll(gen, []byte("\r\n"), []byte("\n")))
	if hex.EncodeToString(genSum[:]) != jsPlatformGeneratorSum {
		t.Error("gen/jsplatform.cjs changed since jsplatform_gen.go was written; regenerate it")
	}
	for _, n := range strings.Fields(jsPlatformTypeNames) {
		if isJSPlatformGlobal("a.ts", Ref{Name: n}) {
			t.Errorf("%s is a type only, but is accepted as a call", n)
		}
	}
}
