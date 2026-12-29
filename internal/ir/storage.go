package ir

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/inth3shadows/runecho/internal/store"
)

// DefaultIRPath is the default location for IR storage.
const DefaultIRPath = ".ai/ir.json"

// IRVersion is the current IR format version. v2 added per-file Refs (bare call
// sites); v3 added per-symbol body hashes; v4 added per-symbol start lines. v5
// unifies the per-symbol data into a single FileIR.Symbols slice — the on-disk
// JSON still emits the legacy functions/classes/exports/imports arrays and the
// symbol_hashes/symbol_lines maps for backward compatibility (e.g. kb-mcp reads
// functions/classes), alongside a canonical `symbols` array. v6 adds body hashes
// for class/struct symbols (previously located but never hashed). v7 adds the
// "unexported" and "field" symbol kinds for Go. A loaded IR with an older
// version must be fully regenerated, not incrementally updated — Update reuses
// unchanged-file entries verbatim, which would leave new fields (or, as of v6,
// newly-populated existing fields) empty/stale forever.
//
// v7 is exactly the case that warning describes, and skipping the bump would
// have been silent and severe rather than merely stale: UpdateCtx reuses any
// file whose content hash is unchanged, so on upgrade every untouched Go file
// would keep a symbol list with no unexported entries — while the guard, in the
// same release, starts validating unexported references against that list. Every
// such reference would read as a hallucination until someone happened to run a
// full reindex.
//
// Raise it whenever extraction returns something different for the same text, not
// only for a new field: a parser upgrade counts (parserpin_test.go reminds you).
// Never go back to an earlier number, because an index written under it may still
// be on disk.
//
// v8 is the upgrade to gotreesitter 0.59.0. The fields are as in v7.
const IRVersion = 8

// InternalKinds are symbol kinds indexed for edit-time resolution only. They are
// deliberately absent from the surfaces that describe a codebase to a reader —
// `structure` and the snapshot diff — because those answer "what is this package"
// and "what changed in it", questions whose answers did not include a struct
// field or an unexported helper before these kinds existed and should not start
// now. `structure` in particular is sold on compact responses, and Go repos carry
// far more unexported declarations and fields than exported ones.
//
// A named lookup (`locate`, the claims check) deliberately DOES search them: the
// question there is "does this name exist", where a match is the truthful answer
// regardless of kind.
var InternalKinds = map[string]bool{"unexported": true, "field": true}

// VisibleSymbols returns syms without the internal kinds, preserving order.
func VisibleSymbols(syms []Symbol) []Symbol {
	out := make([]Symbol, 0, len(syms))
	for _, s := range syms {
		if !InternalKinds[s.Kind] {
			out = append(out, s)
		}
	}
	return out
}

// IR represents the complete intermediate representation of a codebase.
type IR struct {
	Version  int               `json:"version"`
	RootHash string            `json:"root_hash"`
	Files    map[string]FileIR `json:"-"` // Excluded from direct marshalling
}

// Symbol is one declared symbol. Kind is function | class | export | import |
// import_name | export_wildcard (a JS/TS bare `export * from './mod'`
// specifier — see FileStructure.WildcardReexports). Line is the 1-based start
// line (0 = unknown). Hash is the symbol's body hash, empty unless the parser
// isolated a body (AST functions/methods carry it).
type Symbol struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Line int    `json:"line,omitempty"`
	Hash string `json:"hash,omitempty"`
	// Doc is the first line of the symbol's doc comment, verbatim and never
	// generated; empty (and omitted) when the symbol carries none. Unlike every
	// other field here it describes human text rather than code, so it can drift
	// from what the symbol actually does — see FileStructure.SymbolDocs for why
	// it is called "doc" and not "purpose". It is deliberately NOT persisted to
	// the snapshot store: `structure` reparses live, so the field is always as
	// fresh as the file, and no migration is needed to ship it.
	Doc string `json:"doc,omitempty"`
}

// FileIR represents the parsed structure of a single file. Symbols is the
// canonical per-symbol model (sorted by kind, then name); the legacy parallel
// arrays/maps that .ai/ir.json still carries are derived at the JSON boundary by
// MarshalJSON. Custom Marshal/UnmarshalJSON bridge the two, so existing
// consumers of the legacy fields keep working while internal code uses Symbols.
type FileIR struct {
	Hash    string   // SHA256 lowercase hex
	Symbols []Symbol // canonical symbol set; kept sorted by (kind, name)
	// Refs are the bare function-call targets that appear in the file, sorted
	// and deduplicated (IR v2). Extraction is shared with runecho-guard
	// (guard.ExtractRefs) so edit-time validation and index-time facts can
	// never disagree.
	Refs []string
}

// namesOf returns the names of all symbols of the given kind. Symbols is kept
// sorted by (kind, name), so the result is sorted.
func (f FileIR) namesOf(kind string) []string {
	var out []string
	for _, s := range f.Symbols {
		if s.Kind == kind {
			out = append(out, s.Name)
		}
	}
	return out
}

// sortSymbols orders symbols deterministically by kind, then name.
func sortSymbols(syms []Symbol) {
	sort.Slice(syms, func(i, j int) bool {
		if syms[i].Kind != syms[j].Kind {
			return syms[i].Kind < syms[j].Kind
		}
		return syms[i].Name < syms[j].Name
	})
}

// fileIRJSON is the on-disk shape of a FileIR: the canonical `symbols` array
// PLUS the legacy fields, kept so existing .ai/ir.json consumers do not break.
type fileIRJSON struct {
	Hash         string            `json:"hash"`
	Imports      []string          `json:"imports"`
	Functions    []string          `json:"functions"`
	Classes      []string          `json:"classes"`
	Exports      []string          `json:"exports"`
	Refs         []string          `json:"refs"`
	SymbolHashes map[string]string `json:"symbol_hashes,omitempty"`
	SymbolLines  map[string]int    `json:"symbol_lines,omitempty"`
	Symbols      []Symbol          `json:"symbols"`
}

func emptySliceIfNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// MarshalJSON emits the legacy arrays/maps (derived from Symbols) for backward
// compatibility, plus the canonical `symbols` array (IR v5). Output is
// deterministic: namesOf preserves the (kind, name) sort.
func (f FileIR) MarshalJSON() ([]byte, error) {
	hashes := map[string]string{}
	lines := map[string]int{}
	for _, s := range f.Symbols {
		key := s.Kind + ":" + s.Name
		if s.Hash != "" {
			hashes[key] = s.Hash
		}
		if s.Line != 0 {
			lines[key] = s.Line
		}
	}
	out := fileIRJSON{
		Hash:      f.Hash,
		Imports:   emptySliceIfNil(f.namesOf("import")),
		Functions: emptySliceIfNil(f.namesOf("function")),
		Classes:   emptySliceIfNil(f.namesOf("class")),
		Exports:   emptySliceIfNil(f.namesOf("export")),
		Refs:      emptySliceIfNil(f.Refs),
		Symbols:   emptySliceIfNil(f.Symbols),
	}
	if len(hashes) > 0 {
		out.SymbolHashes = hashes
	}
	if len(lines) > 0 {
		out.SymbolLines = lines
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads either the v5 shape (canonical `symbols`) or a legacy
// pre-v5 ir.json (parallel arrays + symbol_hashes/symbol_lines maps), so an
// older on-disk IR still loads before the version guard regenerates it.
func (f *FileIR) UnmarshalJSON(data []byte) error {
	var in fileIRJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	f.Hash = in.Hash
	f.Refs = in.Refs
	if len(in.Symbols) > 0 {
		f.Symbols = in.Symbols
	} else {
		f.Symbols = legacySymbols(in)
	}
	sortSymbols(f.Symbols)
	return nil
}

// legacySymbols reconstructs the Symbols slice from a pre-v5 ir.json's parallel
// arrays and "kind:name"-keyed hash/line maps.
func legacySymbols(in fileIRJSON) []Symbol {
	var syms []Symbol
	add := func(names []string, kind string) {
		for _, n := range names {
			key := kind + ":" + n
			syms = append(syms, Symbol{Name: n, Kind: kind, Line: in.SymbolLines[key], Hash: in.SymbolHashes[key]})
		}
	}
	add(in.Functions, "function")
	add(in.Classes, "class")
	add(in.Exports, "export")
	add(in.Imports, "import")
	return syms
}

// MarshalJSON implements deterministic JSON marshalling for IR.
// Files are sorted by path to ensure stable output across runs.
func (ir *IR) MarshalJSON() ([]byte, error) {
	// encoding/json sorts map keys before encoding (since Go 1.12), so file
	// ordering in the output is already deterministic — no need to pre-sort into
	// a second map; marshal ir.Files directly.
	return json.MarshalIndent(&struct {
		Version  int               `json:"version"`
		RootHash string            `json:"root_hash"`
		Files    map[string]FileIR `json:"files"`
	}{
		Version:  ir.Version,
		RootHash: ir.RootHash,
		Files:    ir.Files,
	}, "", "  ")
}

// UnmarshalJSON implements JSON unmarshalling for IR.
func (ir *IR) UnmarshalJSON(data []byte) error {
	aux := &struct {
		Version  int               `json:"version"`
		RootHash string            `json:"root_hash"`
		Files    map[string]FileIR `json:"files"`
	}{}

	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}

	ir.Version = aux.Version
	ir.RootHash = aux.RootHash
	ir.Files = aux.Files

	return nil
}

// Save writes IR to a file with deterministic formatting.
// If path is empty string, uses DefaultIRPath.
func (ir *IR) Save(path string) error { return ir.save(path, 0) }

// ErrTooLarge is returned by SaveReadable for an index Load would refuse.
var ErrTooLarge = errors.New("IR exceeds the size cap Load accepts")

// SaveReadable is Save, except that an index too large for Load is not written:
// the background build would otherwise repeat a build nothing can read.
func (ir *IR) SaveReadable(path string) error { return ir.save(path, maxIRBytes) }

func (ir *IR) save(path string, max int) error {
	if path == "" {
		path = DefaultIRPath
	}

	// Ensure the parent dir exists — the DefaultIRPath default (.ai/ir.json)
	// must work standalone, not only when the caller pre-created .ai/. Only that
	// one level: MkdirAll would bring back a worktree removed during a build, and
	// `git worktree add` then refuses the path (#580).
	if dir := filepath.Dir(path); dir != "." {
		// 0700 dir / 0600 file (below): the IR holds symbol and import names
		// derived from the source; keep it owner-only rather than world-readable
		// on a shared host, consistent with the central store's perms.
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("failed to create IR dir: %w", err)
		}
		if filepath.Base(dir) == ".ai" {
			ensureSelfIgnore(dir)
		}
	}

	data, err := json.Marshal(ir)
	if err != nil {
		return fmt.Errorf("failed to marshal IR: %w", err)
	}
	if max > 0 && len(data) > max {
		return ErrTooLarge
	}

	// Reap temp files orphaned by a prior crash/kill between CreateTemp and Rename
	// in store.AtomicWriteFile below. Unique temp names never self-overwrite, so
	// these only accumulate on abnormal exit; age-gated so a live concurrent Save's
	// in-flight temp is never removed. Best-effort — the glob pattern matches the
	// helper's "<base>.tmp-*" names.
	if stale, _ := filepath.Glob(path + ".tmp-*"); len(stale) > 0 {
		for _, s := range stale {
			if fi, err := os.Stat(s); err == nil && time.Since(fi.ModTime()) > time.Hour {
				_ = os.Remove(s)
			}
		}
	}

	// Write atomically (temp file + rename): a crash mid-write must never leave a
	// half-written ir.json that fails to unmarshal, and a unique per-call temp name
	// keeps two concurrent Saves (concurrent PostToolUse hooks hit exactly this)
	// from interleaving into one file and renaming a torn mix into place.
	if err := store.AtomicWriteFile(path, data); err != nil {
		return fmt.Errorf("failed to save IR file: %w", err)
	}
	return nil
}

// selfIgnoreContent is the .ai/.gitignore runecho writes (#550). It lists only
// runecho's own files, anchored to this directory: a repo that keeps its own
// files in .ai/ (AI rules, prompts) must still see new ones in git status, so
// "*" is wrong here (PR #551 F1). The .gitignore.tmp-* line hides a temp a kill
// left behind on an earlier attempt.
const selfIgnoreContent = `# Written by runecho: hides runecho's own files from git (#550).
/.gitignore
/.gitignore.tmp-*
/ir.json
/ir.json.tmp-*
`

// linkSelfIgnore is os.Link, swappable so a test can check that .gitignore only
// ever appears complete.
var linkSelfIgnore = os.Link

// ensureSelfIgnore writes dir/.gitignore (selfIgnoreContent) unless one exists,
// so git does not list runecho's IR as untracked regardless of the host repo's
// own ignore config (#550), except in the cases below. Without it, scanners
// that take their file list from git (e.g. gitleaks' generic-api-key on symbol
// names, via `git ls-files --others`) flag ir.json. Tools that walk the
// filesystem still read it.
//
// Best-effort: every failure is silent and never fails the Save.
//   - Existing .gitignore: left alone; link refuses to replace it.
//   - Symlinked dir: skipped, so a repo-controlled .ai link cannot plant an
//     ignore file in another directory (F3).
//   - Kill mid-write: the content goes to a temp file that is linked into place
//     only when complete, so a kill never leaves an empty .gitignore that
//     "exists" protects forever (F2).
//   - Mode 0644: the file holds no secret, and another uid running git on the
//     checkout must be able to read it (F4).
func ensureSelfIgnore(dir string) {
	if fi, err := os.Lstat(dir); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		return
	}
	target := filepath.Join(dir, ".gitignore")
	if _, err := os.Lstat(target); err == nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".gitignore.tmp-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.WriteString(selfIgnoreContent)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Chmod(tmp.Name(), 0644) != nil {
		return
	}
	_ = linkSelfIgnore(tmp.Name(), target)
}

// RemoveSaved deletes what Save wrote under root, then .ai if that leaves it
// empty. For a build whose worktree was removed while it was saving. A symlinked
// .ai is left alone: its target is not part of the root.
func RemoveSaved(root string) {
	dir := filepath.Join(root, ".ai")
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return
	}
	_ = os.Remove(filepath.Join(dir, "ir.json"))
	ignore := filepath.Join(dir, ".gitignore")
	if b, err := os.ReadFile(ignore); err == nil && string(b) == selfIgnoreContent {
		_ = os.Remove(ignore)
	}
	_ = os.Remove(dir) // fails, harmlessly, on a directory with content
}

// maxIRBytes caps the size of an .ai/ir.json Load will read into memory. The IR
// holds only symbol names, hashes, and line numbers, so even a large monorepo
// stays far below this. The cap stops a crafted or corrupt file — e.g. one
// planted in an untrusted repo, which the PostToolUse guard auto-reads on every
// edit (refreshIRForFile) — from OOMing the process. An oversized file returns
// an error; the auto-refresh hook already degrades to a full regenerate when
// Load errors, so it self-heals rather than trusting the giant file.
const maxIRBytes = 100 << 20 // 100 MiB

// Load reads IR from a file.
func Load(path string) (*IR, error) { return loadCapped(path, maxIRBytes) }

// loadCapped is Load with an explicit size limit (seam for tests). It reads at
// most max+1 bytes so a giant file never fully buffers, then rejects if the file
// exceeds max.
func loadCapped(path string, max int64) (*IR, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read IR file: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read IR file: %w", err)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("IR file %q exceeds size cap of %d bytes", path, max)
	}

	var ir IR
	if err := json.Unmarshal(data, &ir); err != nil {
		return nil, fmt.Errorf("failed to unmarshal IR: %w", err)
	}

	return &ir, nil
}
