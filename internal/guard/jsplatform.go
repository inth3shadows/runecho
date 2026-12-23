package guard

import (
	"strings"
	"sync"
)

// jsPlatform holds the generated lists as sets, built only when a JS/TS name is
// otherwise unresolved.
var jsPlatform = sync.OnceValue(func() (p struct{ values, types map[string]struct{} }) {
	p.values = setOf(strings.Fields(jsPlatformValueNames)...)
	p.types = setOf(strings.Fields(jsPlatformTypeNames)...)
	return p
})

// isJSPlatformGlobal reports whether ref, found in the file at path, names
// something TypeScript's libraries or @types/node provide without an import
// (#581). Apps Script (.gs) runs without either.
//
// It answers "is this name unknown?" and nothing else. The names are not in
// jsBuiltins because a project may define its own Comment or Node: skipping them
// at extraction would drop those references from the index, and the call-shape
// check would stop checking their arguments.
func isJSPlatformGlobal(path string, ref Ref) bool {
	if strings.HasSuffix(path, ".gs") {
		return false
	}
	p := jsPlatform()
	if _, ok := p.values[ref.Name]; ok {
		return true
	}
	// Only TypeScript has annotations; in .js, `key: Name` is an object value.
	if !ref.InType || !(strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".tsx")) {
		return false
	}
	_, ok := p.types[ref.Name]
	return ok
}
