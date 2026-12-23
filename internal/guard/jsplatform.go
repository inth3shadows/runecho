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

// isJSPlatformGlobal reports whether ref names something TypeScript's libraries
// or @types/node provide without an import (#581).
//
// It answers "is this name unknown?" and nothing else. The names are not in
// jsBuiltins because a project may define its own Comment or Node: skipping them
// at extraction would drop those references from the index, and the call-shape
// check would stop checking their arguments.
func isJSPlatformGlobal(ref Ref) bool {
	p := jsPlatform()
	if _, ok := p.values[ref.Name]; ok {
		return true
	}
	if !ref.InType {
		return false
	}
	_, ok := p.types[ref.Name]
	return ok
}
