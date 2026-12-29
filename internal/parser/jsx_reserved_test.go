package parser

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	ts "github.com/odvcencio/gotreesitter"
)

// jsxReservedWords are the words that gotreesitter 0.59.0, like the C grammar it
// follows, rejects as JSX attribute names although JSX allows them. They are
// listed again here so that dropping one from the pattern fails a test.
var jsxReservedWords = strings.Fields(`break case catch class const continue
	debugger default delete do else export extends false finally for function if
	import in instanceof new null return super switch this throw true try typeof
	var void while with`)

func TestMaskJSXReservedAttrs(t *testing.T) {
	type tc struct{ in, want string }
	cases := []tc{
		{`<a class = "x">`, `<a _____ = "x">`},
		{`<a class='x' for="y">`, `<a _____='x' ___="y">`},
		{`<a class=<b/>>`, `<a _____=<b/>>`},
		{"<a\n\tclass\n=\n{x}>", "<a\n\t_____\n=\n{x}>"},
		// Not an attribute name, or not a reserved word: left alone.
		{`<a className="x" data-for="y" html:for="z">`, ""},
		{`<a class />`, ""},
		{`if (this == "x") { return "y" }`, ""},
		{`this.for = "x"`, ""},
	}
	for _, w := range jsxReservedWords {
		cases = append(cases, tc{fmt.Sprintf(`<a %s="x">`, w), fmt.Sprintf(`<a %s="x">`, strings.Repeat("_", len(w)))})
	}
	for _, c := range cases {
		src := []byte(c.in)
		if got := string(maskJSXReservedAttrs(src)); got != c.want {
			t.Errorf("mask(%q) = %q, want %q", c.in, got, c.want)
		}
		if string(src) != c.in {
			t.Errorf("mask changed its input %q to %q", c.in, src)
		}
	}
}

// TestJSXReservedWords: with a grammar that rejects the word, the class is lost
// and its methods come out unqualified and without their hashes.
func TestJSXReservedWords(t *testing.T) {
	for _, w := range jsxReservedWords {
		src := fmt.Sprintf(`export class Panel extends Component {
  load() { return 1; }
  render() { return <div %s="svc">x</div>; }
}
export function B() { return 1; }
`, w)
		for _, ext := range []string{".js", ".jsx"} {
			fs, err := NewJSParser().ParseExt(src, ext)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"B", "Panel.load", "Panel.render"}; !reflect.DeepEqual(fs.Functions, want) {
				t.Errorf("%s %s: functions %v, want %v", ext, w, fs.Functions, want)
			}
			if want := []string{"B", "Panel"}; !reflect.DeepEqual(fs.Exports, want) {
				t.Errorf("%s %s: exports %v, want %v", ext, w, fs.Exports, want)
			}
			if len(fs.SymbolHashes) != 4 {
				t.Errorf("%s %s: hashes %v, want 4", ext, w, fs.SymbolHashes)
			}
		}
	}
}

// TestJSXMaskKeepsText: a retry reads names, hashes and imports from the file as
// written, also where the pattern matched something that is not an attribute.
func TestJSXMaskKeepsText(t *testing.T) {
	render := `render() {
    // a comment with for = "x"
    const s = 'text with class = "x"', u = ` + "`tpl if = '${s}'`" + `;
    return <label for="name" class={s}>{u}</label>;
  }`
	// Reserved words are no variable names. This line makes the first parse fail
	// with any grammar, so the retry runs, and it parses once masked.
	src := `const class = "x";
import dep from "pkg for = 'y'";
export class Panel {
  static for = {};
  ` + render + `
}
`
	fs, err := NewJSParser().ParseExt(src, ".jsx")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Panel.render"}; !reflect.DeepEqual(fs.Functions, want) {
		t.Errorf("functions %v, want %v", fs.Functions, want)
	}
	if want := hashBytesHex([]byte(render)); fs.SymbolHashes["function:Panel.render"] != want {
		t.Errorf("render is not hashed from the text as written: %v", fs.SymbolHashes)
	}
	if want := []string{"pkg for = 'y'"}; !reflect.DeepEqual(fs.Imports, want) {
		t.Errorf("imports %q, want %q", fs.Imports, want)
	}
	if got := fs.SymbolLines["function:Panel.render"]; got != 5 {
		t.Errorf("render is on line %d, want 5", got)
	}
}

// TestJSXRetryKeepsRealErrors: when the retry has errors too, the first tree
// stays, and with it today's regex fallback.
func TestJSXRetryKeepsRealErrors(t *testing.T) {
	lang := jsLanguageFor(".jsx")
	src := []byte("const class = \"x\";\nclass Panel {\n  render() { return <div class=\"svc\">x</div>;\n}\nfunction B() { return 1; }\n")
	first, err := ts.NewParser(lang).Parse(src)
	if err != nil || !first.RootNode().HasError() {
		t.Fatalf("the fixture must not parse (err %v)", err)
	}
	got, err := jsParseTree(src, lang)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := got.RootNode().SExpr(lang), first.RootNode().SExpr(lang); a != b {
		t.Errorf("got the retry's tree:\n%s\nwant the first one:\n%s", a, b)
	}
}

// TestJSXRetrySkipsTypeScript: the TypeScript grammars accept these names, so an
// error there is something else.
func TestJSXRetrySkipsTypeScript(t *testing.T) {
	src := []byte("f(\n class = \"x\");\n") // no grammar takes this; masked, all do
	for ext, wantError := range map[string]bool{".js": false, ".ts": true, ".tsx": true} {
		tree, err := jsParseTree(src, jsLanguageFor(ext))
		if err != nil {
			t.Fatal(err)
		}
		if got := tree.RootNode().HasError(); got != wantError {
			t.Errorf("%s: HasError = %v, want %v", ext, got, wantError)
		}
	}
}
