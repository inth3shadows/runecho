package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
)

// liveIR builds a deterministic full IR for the repo's current code.
// Uses ir.DefaultIgnoredPaths — the single canonical list shared with the CLI
// so oracle hashes are always identical to stored snapshot hashes.

// Oracle exposes deterministic, read-only structure/drift queries over the
// central store. Every tool resolves a repo by its enrolled name, so the oracle
// only ever answers for repos in the registry.
type Oracle struct {
	db     *snapshot.DB
	dbPath string
}

// NewOracle builds an oracle over the central store at dbPath. db is nil when a
// pending upgrade kept it from opening; the oracle then opens it once it can.
// The oracle owns db: release it with Close.
func NewOracle(db *snapshot.DB, dbPath string) *Oracle {
	return &Oracle{db: db, dbPath: dbPath}
}

// Close releases the store.
func (o *Oracle) Close() error {
	if o.db == nil {
		return nil
	}
	err := o.db.Close()
	o.db = nil
	return err
}

// ready makes o.db usable for one call. A server lives for a whole session, so
// the store can be upgraded, or wait for an upgrade, while it runs (#441).
func (o *Oracle) ready() error {
	if o.db != nil {
		current, err := o.db.SchemaCurrent()
		if err != nil {
			return staleServer(err)
		}
		if current {
			return nil
		}
		// An older store was written over this one through SQLite. Reopen says
		// what it needs.
		if err := o.Close(); err != nil {
			return err
		}
	}
	db, err := snapshot.Reopen(o.dbPath)
	if err != nil {
		return staleServer(err)
	}
	o.db = db
	return nil
}

// staleServer adds the way out when the store is newer than this server. The
// binary on disk is usually already the right one.
func staleServer(err error) error {
	if errors.Is(err, snapshot.ErrSchemaNewer) {
		return fmt.Errorf("the store was upgraded after this server started: restart runecho-mcp (%w)", err)
	}
	return err
}

// guarded runs a tool only against a store whose schema this server knows. It
// looks again afterwards: an upgrade can commit while a tool is parsing the
// repo, and what the tool then read, or failed to read, means nothing.
func (o *Oracle) guarded(tool func(json.RawMessage) (string, error)) func(json.RawMessage) (string, error) {
	return func(args json.RawMessage) (string, error) {
		if err := o.ready(); err != nil {
			return "", err
		}
		text, err := tool(args)
		current, verr := o.db.SchemaCurrent()
		if verr == nil && !current {
			verr = errors.New("the store was replaced while this tool ran: call it again")
		}
		if verr != nil && (err == nil || errors.Is(verr, snapshot.ErrSchemaNewer)) {
			return "", staleServer(verr)
		}
		return text, err
	}
}

// oracleAnnotations is applied to every oracle tool: all six only ever read the
// local store or the live repo on disk, never write, and never touch the
// network, so the same MCP tool-annotation hints hold for all of them.
var oracleAnnotations = map[string]any{
	"readOnlyHint":   true,
	"idempotentHint": true,
	"openWorldHint":  false,
}

// Register wires the oracle's tools onto the server.
func (o *Oracle) Register(s *Server) {
	s.Register(Tool{
		Name:        "structure",
		Description: "Deterministic structure (files + symbols) of an enrolled repo's current code. Use to ground claims about what functions/types/exports exist. Scope with `paths` globs and pick a `detail` level to keep responses small.",
		InputSchema: structureSchema(),
		Annotations: oracleAnnotations,
		Handler:     o.guarded(o.structure),
	})
	s.Register(Tool{
		Name:        "diff",
		Description: "Structural drift for an enrolled repo: files and symbols added, removed, or whose body hash changed. With a+b (snapshot ids) diffs those snapshots; with `since`=label diffs that snapshot vs live code; default diffs the latest snapshot vs live code. Errors if the repo is not enrolled.",
		InputSchema: diffSchema(),
		Annotations: oracleAnnotations,
		Handler:     o.guarded(o.diff),
	})
	s.Register(Tool{
		Name:        "hash",
		Description: "Deterministic root hash + file count of an enrolled repo's current code. Same code → identical hash across machines. Use to confirm two machines/checkouts hold identical code, or that code changed since a stored hash (compare with `status`'s latest stored hash). Errors if the repo is not enrolled.",
		InputSchema: repoSchema("name of an enrolled repo"),
		Annotations: oracleAnnotations,
		Handler:     o.guarded(o.hash),
	})
	s.Register(Tool{
		Name:        "status",
		Description: "Per-repo index health: last indexed, staleness, parse errors, coverage %, snapshot count, latest stored hash, file cap. Use to judge the stored index that `diff`'s default baseline and the guard read from (a stale index means a stale baseline), and to check coverage before trusting a `structure`/`locate` miss: those parse live code on every call, so staleness does not affect them, but the file cap does, and coverage below 100% means files they never see. For the store as a whole use `health`. Errors if the repo is not enrolled.",
		InputSchema: repoSchema("name of an enrolled repo"),
		Annotations: oracleAnnotations,
		Handler:     o.guarded(o.status),
	})
	s.Register(Tool{
		Name:        "health",
		Description: "Store-wide health: schema version, integrity check, enrolled repo names and count, db path. Use once to check the store itself is sound (integrity, schema) or to list what is enrolled; for one repo's freshness use `status`. Takes no arguments.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		Annotations: oracleAnnotations,
		Handler:     o.guarded(o.health),
	})
	s.Register(Tool{
		Name:        "locate",
		Description: "Deterministically locate symbols in an enrolled repo: name → file:line (+ short body hash). Pass `symbol` to find a specific definition without grepping (a named lookup searches every kind); omit it to list all (capped, paginate with `offset`) — the unfiltered list defaults to functions+classes. Use this to verify a symbol exists before claiming it does: a zero-match result is definitive (parsed from the live AST), unlike grep, which can miss real symbols (formatting/whitespace variance, multi-line signatures) or hit false positives (comments, strings).",
		InputSchema: locateSchema(),
		Annotations: oracleAnnotations,
		Handler:     o.guarded(o.locate),
	})
}

// --- argument helpers ---

type repoArg struct {
	Repo string `json:"repo"`
}

func repoSchema(desc string) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo": map[string]any{"type": "string", "description": desc},
		},
		"required": []string{"repo"},
	}
}

type structArg struct {
	Repo   string   `json:"repo"`
	Paths  []string `json:"paths"`
	Detail Detail   `json:"detail"`
}

// Detail is a validated structure tool detail level. A Detail value is one of
// the four enum members from structureSchema (tree/symbols/hashes/full) — the
// same vocabulary the schema advertises. Distilled by ParseDetail at the tool
// boundary, so the per-call-site switch no longer re-validates a raw string:
// by the time a Detail reaches the structure projection, it has already
// survived the parse gate. Zero Detail is invalid (the zero value is not a
// member of the enum).
type Detail string

const (
	DetailTree    Detail = "tree"
	DetailSymbols Detail = "symbols"
	DetailHashes  Detail = "hashes"
	DetailFull    Detail = "full"
)

// detailValues is the single list of Detail members: structureSchema's enum and
// ParseDetail's accepted set and error text are all built from it, so the
// advertised schema and the parse gate cannot drift apart (#365).
var detailValues = []Detail{DetailTree, DetailSymbols, DetailHashes, DetailFull}

// detailEnum renders detailValues for the JSON schema and for error messages.
func detailEnum() []string {
	out := make([]string, len(detailValues))
	for i, d := range detailValues {
		out[i] = string(d)
	}
	return out
}

// ParseDetail turns a raw wire string into a Detail, or "" plus an error naming
// the expected members. An empty raw string is NOT valid (structure never sends
// one — the default is applied before parsing by the schema's absence of a
// default, then again here only as defense-in-depth); callers that need the
// symbols default apply it before calling.
func ParseDetail(raw string) (Detail, error) {
	for _, d := range detailValues {
		if Detail(raw) == d {
			return d, nil
		}
	}
	return "", fmt.Errorf("bad detail %q: want %s", raw, strings.Join(detailEnum(), "|"))
}

func structureSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":  map[string]any{"type": "string", "description": "name of an enrolled repo (see `health`/registry)"},
			"paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "optional glob filters; return only matching files (e.g. \"internal/mcp/**\" or \"*.go\"). `**` matches across directories. Omit for the whole repo."},
			"detail": map[string]any{"type": "string", "enum": detailEnum(),
				"description": "tree = file paths + symbol counts only (cheapest); symbols (default) = per-file symbols[] (name/kind/line, plus `doc` — the verbatim first line of the symbol's doc comment where it has one, absent otherwise; it is the one field NOT verified against the code, so treat it as what the author wrote, not as checked intent) + refs; hashes = symbols plus each symbol's content hash (~2.5x the tokens; only needed to detect body-level drift, which `hash`/`diff`/`status` answer far more cheaply); full = also the legacy imports/functions/classes/exports arrays + symbol_hashes (redundant with symbols[], for back-compat)"},
		},
		"required": []string{"repo"},
	}
}

// matchAnyGlob reports whether p matches any of the patterns. Supports a single
// "**" (matches across directory separators) plus stdlib path.Match for simple
// patterns; a bare directory prefix (e.g. "internal/mcp") also matches its tree.
func matchAnyGlob(patterns []string, p string) bool {
	for _, pat := range patterns {
		if matchGlob(pat, p) {
			return true
		}
	}
	return false
}

func matchGlob(pattern, p string) bool {
	if strings.Contains(pattern, "**") {
		// Split on every "**" (not just the first) so a pattern with two or more
		// globstars matches correctly instead of leaving a literal "**" in the
		// suffix that can never match a real path.
		return matchGlobstar(strings.Split(pattern, "**"), p)
	}
	if ok, _ := path.Match(pattern, p); ok {
		return true
	}
	// allow a plain directory prefix to select its whole subtree
	return strings.HasPrefix(p, strings.TrimSuffix(pattern, "/")+"/")
}

// matchGlobstar matches p against a pattern that was split on "**". Each "**"
// matches any number of path components (including zero); the literal segments
// between globstars must appear in order, anchored on path-component boundaries
// so "internal/mcp/**" does not match the sibling "internal/mcp2/...", nor
// "**/x.go" match "myx.go". segs always has len >= 2 (one "**" → two segments).
func matchGlobstar(segs []string, p string) bool {
	// First segment is a prefix anchor.
	if first := strings.TrimSuffix(segs[0], "/"); first != "" {
		switch {
		case p == first:
			p = ""
		case strings.HasPrefix(p, first+"/"):
			p = strings.TrimPrefix(p, first) // keep the leading "/" for boundary search
		default:
			return false
		}
	}
	// Middle segments must each appear, in order, on a component boundary.
	for _, seg := range segs[1 : len(segs)-1] {
		m := strings.Trim(seg, "/")
		if m == "" {
			continue
		}
		switch {
		case strings.HasPrefix(p, m+"/"):
			p = p[len(m):]
		case strings.HasPrefix(p, "/"+m+"/"):
			p = p[len(m)+1:]
		default:
			if idx := strings.Index(p, "/"+m+"/"); idx >= 0 {
				p = p[idx+len(m)+1:]
			} else if p == m || strings.HasSuffix(p, "/"+m) {
				// The literal is the FINAL path component ("**/a/**" vs "x/a"):
				// a trailing "**" matches zero components, so consuming the rest
				// of the path here is correct — any later non-empty segment then
				// rightly fails against the now-empty remainder.
				p = ""
			} else {
				return false
			}
		}
	}
	// Last segment is a suffix anchor.
	if last := strings.TrimPrefix(segs[len(segs)-1], "/"); last != "" {
		if p != last && !strings.HasSuffix(p, "/"+last) {
			return false
		}
	}
	return true
}

func diffSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":    map[string]any{"type": "string", "description": "name of an enrolled repo"},
			"a":       map[string]any{"type": "integer", "description": "snapshot id A (with b)"},
			"b":       map[string]any{"type": "integer", "description": "snapshot id B (with a)"},
			"since":   map[string]any{"type": "string", "description": "diff latest snapshot with this label vs live code"},
			"session": map[string]any{"type": "string", "description": "with `since`: pin the reference snapshot to this session id"},
		},
		"required": []string{"repo"},
	}
}

func locateSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"repo":   map[string]any{"type": "string", "description": "name of an enrolled repo"},
			"symbol": map[string]any{"type": "string", "description": "symbol to locate: matches by exact name, name prefix, or last dotted segment (e.g. \"fetch\" finds \"Reader.fetch\"). Omit to list all (capped)."},
			"kind":   map[string]any{"type": "string", "description": "restrict to func|class|export|import (default: func+class)"},
			"offset": map[string]any{"type": "integer", "minimum": 0, "description": "skip this many matches before returning a page (default 0). Page again with the response's next_offset until it's absent."},
		},
		"required": []string{"repo"},
	}
}

// resolveRepo looks up an enrolled repo by name.
func (o *Oracle) resolveRepo(name string) (*snapshot.Repo, error) {
	if name == "" {
		return nil, fmt.Errorf("missing required arg: repo")
	}
	repo, err := o.db.GetRepoByName(name)
	if err != nil {
		return nil, err
	}
	if repo == nil {
		return nil, fmt.Errorf("repo %q is not enrolled; enroll it with `runecho-ir repo add`", name)
	}
	return repo, nil
}

// liveIR builds a deterministic full IR for path, applying fileCap (0 = unlimited)
// so the live IR is generated under the same cap as the repo's stored snapshots.
// A mismatch here would make every diff/hash report phantom drift for capped repos.
func liveIR(path string, fileCap int) (*ir.IR, error) {
	irData, _, err := liveIRWithStats(path, fileCap)
	return irData, err
}

// liveIRWithStats is liveIR plus the walk's coverage/skip counters, for the
// callers that report which files the indexer declined. Kept as the single
// implementation so the two cannot walk under different settings.
func liveIRWithStats(path string, fileCap int) (*ir.IR, ir.Stats, error) {
	gen := ir.NewGenerator(ir.GeneratorConfig{IgnoredPaths: ir.DefaultIgnoredPaths, FileCap: fileCap})
	// A fresh IR is built on every MCP call, so an unbounded walk (huge repo,
	// stalled FS) would hang the agent's request with no recourse. Set the
	// per-request deadline explicitly here — rather than leaning on the package
	// default — so the MCP budget is visible at the hot path.
	ctx, cancel := context.WithTimeout(context.Background(), ir.DefaultGenerateTimeout)
	defer cancel()
	return gen.GenerateCtx(ctx, path)
}

// maxMCPSkips clips the skip list on the MCP surface. See the call site in the
// diff tool for why it is tighter than snapshot's own cap.
//
// PER BUCKET, not per payload: TruncateSkips budgets `skipped` and
// `ignored_paths` separately so policy noise cannot evict blind spots, which
// means the worst case is 2n objects. Halved from 50 to 25 when that changed, so
// the ceiling this constant is supposed to express -- roughly fifty path objects
// in an agent's context -- still holds.
const maxMCPSkips = 25

func jsonText(v any) (string, error) {
	// Minified (no indentation): MCP responses are consumed by an LLM, which
	// parses JSON identically regardless of whitespace. Dropping the 2-space
	// indent measured ~23% fewer tokens on structure/diff/locate payloads,
	// losslessly. See ~/.claude/plans/headroom-compression-eval-test-plan.md.
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// --- tools ---

func (o *Oracle) structure(args json.RawMessage) (string, error) {
	var a structArg
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	repo, err := o.resolveRepo(a.Repo)
	if err != nil {
		return "", err
	}
	// Parse, don't validate: the wire's detail string becomes a Detail at the
	// boundary, so every branch below (and the schema's enum) reads one
	// canonical vocabulary. Default applied here once, before the parse gate —
	// the one place structure may legitimately want symbols with no input.
	dv := string(a.Detail)
	if dv == "" {
		dv = "symbols"
	}
	detail, err := ParseDetail(dv)
	if err != nil {
		return "", err
	}
	irData, err := liveIR(repo.EffectiveSourceRoot(), repo.FileCap)
	if err != nil {
		return "", err
	}

	// Select (and sort) the file paths to include, applying `paths` globs.
	paths := make([]string, 0, len(irData.Files))
	for p := range irData.Files {
		if len(a.Paths) == 0 || matchAnyGlob(a.Paths, p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)

	// Project each file to the requested detail level. `symbols` (default) drops
	// the legacy imports/functions/classes/exports arrays + symbol_hashes that
	// FileIR.MarshalJSON emits for on-disk back-compat — all redundant with
	// symbols[] — keeping responses lean without losing information.
	symCount := 0
	files := make(map[string]any, len(paths))
	for _, p := range paths {
		f := irData.Files[p]
		// Internal kinds (unexported declarations, struct fields) are indexed for
		// resolution, not for description — see ir.InternalKinds. Emitting them
		// here would multiply this payload for every Go repo without answering the
		// question `structure` is asked.
		visible := ir.VisibleSymbols(f.Symbols)
		symCount += len(visible)
		switch detail {
		case DetailTree:
			files[p] = map[string]any{"hash": f.Hash, "symbol_count": len(visible)}
		case DetailSymbols:
			files[p] = symbolFile(f, withoutSymbolHashes(visible))
		case DetailHashes:
			files[p] = symbolFile(f, visible)
		case DetailFull:
			files[p] = f // FileIR.MarshalJSON -> legacy arrays + symbols
		}
	}
	return jsonText(map[string]any{
		"repo":         repo.Name,
		"root_hash":    irData.RootHash,
		"file_count":   len(paths),
		"symbol_count": symCount,
		"detail":       detail,
		"files":        files,
	})
}

// symbolFile is the per-file shape shared by `symbols` and `hashes`: they differ
// only in whether each symbol carries its content hash, never in which files or
// symbols are returned.
func symbolFile(f ir.FileIR, syms []ir.Symbol) map[string]any {
	if syms == nil {
		syms = []ir.Symbol{} // emit [] not null, matching the full-shape normalization
	}
	fv := map[string]any{"hash": f.Hash, "symbols": syms}
	if len(f.Refs) > 0 {
		fv["refs"] = f.Refs
	}
	return fv
}

// withoutSymbolHashes returns syms with each Symbol.Hash cleared, so `omitempty`
// drops the field at the JSON boundary.
//
// This is the single most expensive field RunEcho ships. Measured 2026-07-23 on
// this repo (179 files, ~1,864 symbols): the response carrying these hashes is
// 76,278 tokens, the one without them 36,724 — a 52% cut, because roughly 60% of
// the payload was 1,864 unique 64-character SHA-256 strings. They are also
// incompressible by the lossless proxy some clients wrap the server in (measured
// saving: 5%), precisely because each one is unique high-entropy text.
//
// bench/TOKEN-COST.md holds the canonical figures. Keep this comment in step with
// that table rather than quoting a separately-taken measurement — doing exactly
// that is how the two ended up disagreeing.
//
// Nothing an agent reads is lost — every file, symbol, kind and line is
// unchanged. The hash answers "did this symbol's body change", which `hash`,
// `diff` and `status` already answer for 37-135 tokens, and which
// `detail=hashes` still answers here in the original shape. The input slice is
// never mutated: it belongs to the live IR, which other callers share.
func withoutSymbolHashes(syms []ir.Symbol) []ir.Symbol {
	if len(syms) == 0 {
		return syms
	}
	out := make([]ir.Symbol, len(syms))
	copy(out, syms)
	for i := range out {
		out[i].Hash = ""
	}
	return out
}

func (o *Oracle) hash(args json.RawMessage) (string, error) {
	var a repoArg
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	repo, err := o.resolveRepo(a.Repo)
	if err != nil {
		return "", err
	}
	irData, err := liveIR(repo.EffectiveSourceRoot(), repo.FileCap)
	if err != nil {
		return "", err
	}
	return jsonText(map[string]any{
		"repo":       repo.Name,
		"root_hash":  irData.RootHash,
		"file_count": len(irData.Files),
	})
}

func (o *Oracle) diff(args json.RawMessage) (string, error) {
	var a struct {
		Repo    string `json:"repo"`
		A       *int64 `json:"a"`
		B       *int64 `json:"b"`
		Since   string `json:"since"`
		Session string `json:"session"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	repo, err := o.resolveRepo(a.Repo)
	if err != nil {
		return "", err
	}

	// Reject a half-specified pair: with only one of a/b the request would
	// silently fall through to latest-vs-live and answer a different question.
	if (a.A != nil) != (a.B != nil) {
		return "", fmt.Errorf("diff requires both `a` and `b` snapshot ids together, or neither")
	}
	// session only qualifies a since-label lookup; alone (or with a/b) it would
	// silently do nothing — refuse rather than answer a different question.
	if a.Session != "" && a.Since == "" {
		return "", fmt.Errorf("`session` requires `since`")
	}

	var result snapshot.DiffResult

	switch {
	case a.A != nil && a.B != nil:
		metaA, err := o.scopedSnapshot(*a.A, repo.ID)
		if err != nil {
			return "", err
		}
		metaB, err := o.scopedSnapshot(*a.B, repo.ID)
		if err != nil {
			return "", err
		}
		result, err = o.db.Diff(*metaA, *metaB)
		if err != nil {
			return "", err
		}
	case a.Since != "":
		var meta *snapshot.SnapshotMeta
		var err error
		if a.Session != "" {
			meta, err = o.db.GetLatestByLabelSession(repo.ID, a.Since, a.Session)
		} else {
			meta, err = o.db.GetLatestByLabel(repo.ID, a.Since)
		}
		if err != nil {
			return "", err
		}
		if meta == nil {
			if a.Session != "" {
				return "", fmt.Errorf("no snapshot labeled %q with session %q for repo %q", a.Since, a.Session, repo.Name)
			}
			return "", fmt.Errorf("no snapshot labeled %q for repo %q", a.Since, repo.Name)
		}
		live, stats, err := liveIRWithStats(repo.EffectiveSourceRoot(), repo.FileCap)
		if err != nil {
			return "", err
		}
		result, err = o.db.DiffLiveWithStats(*meta, live, stats)
		if err != nil {
			return "", err
		}
	default:
		latest, err := o.db.List(repo.ID, 1)
		if err != nil {
			return "", err
		}
		if len(latest) == 0 {
			return "", fmt.Errorf("repo %q has no snapshots; run `runecho-ir repo reindex %s`", repo.Name, repo.Name)
		}
		live, stats, err := liveIRWithStats(repo.EffectiveSourceRoot(), repo.FileCap)
		if err != nil {
			return "", err
		}
		result, err = o.db.DiffLiveWithStats(latest[0], live, stats)
		if err != nil {
			return "", err
		}
	}

	// Single source of truth for the diff JSON shape, shared with the
	// `runecho-ir diff --json` CLI so the two surfaces cannot drift.
	//
	// The skip list is clipped harder here than on the CLI. This tool exists for
	// context economy -- jsonText minifies for exactly that reason -- and an
	// unclipped list would inject up to MaxRecordedSkips path objects into the
	// agent's context on every diff of a C, Java, or PHP repo. The clip sets
	// skipped_truncated, so the consumer still knows absence no longer implies
	// "indexed"; it is a smaller honest answer, not a quieter one.
	payload := snapshot.DiffPayload(snapshot.TruncateSkips(result, maxMCPSkips))
	payload["repo"] = repo.Name
	return jsonText(payload)
}

// scopedSnapshot fetches a snapshot by id but rejects it if it belongs to a
// different repo — diffs never cross repo boundaries.
func (o *Oracle) scopedSnapshot(id, repoID int64) (*snapshot.SnapshotMeta, error) {
	meta, err := o.db.GetByID(id)
	if err != nil {
		return nil, err
	}
	if meta == nil {
		return nil, fmt.Errorf("snapshot %d not found", id)
	}
	if meta.RepoID != repoID {
		return nil, fmt.Errorf("snapshot %d does not belong to this repo", id)
	}
	return meta, nil
}

func (o *Oracle) status(args json.RawMessage) (string, error) {
	var a repoArg
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	repo, err := o.resolveRepo(a.Repo)
	if err != nil {
		return "", err
	}
	count, err := o.db.CountSnapshots(repo.ID)
	if err != nil {
		return "", err
	}
	out := map[string]any{
		"repo":           repo.Name,
		"id":             repo.ID,
		"path":           repo.Path,
		"file_cap":       repo.FileCap,
		"parse_errors":   repo.ParseErrors,
		"snapshot_count": count,
		"last_indexed":   nil,
		"stale_seconds":  nil,
	}
	if !repo.LastIndexed.IsZero() {
		out["last_indexed"] = repo.LastIndexed.Format(time.RFC3339)
		out["stale_seconds"] = int64(time.Since(repo.LastIndexed).Seconds())
	}
	if latest, err := o.db.List(repo.ID, 1); err == nil && len(latest) == 1 {
		out["latest_root_hash"] = latest[0].RootHash
		// Coverage as of the last walk: indexed (latest snapshot's file count) over
		// supported files seen. supported_seen=0 means no post-V5 reindex yet.
		if repo.SupportedSeen > 0 {
			out["supported_files"] = repo.SupportedSeen
			out["coverage_percent"] = snapshot.CoveragePercent(latest[0].FileCount, repo.SupportedSeen)
		}
	}
	return jsonText(out)
}

// locateMatchCap bounds how many symbols a single locate call returns. A query
// usually narrows to a handful; an unfiltered call on a large repo would dump
// the whole table into the agent's context, defeating the on-demand design.
const locateMatchCap = 200

func (o *Oracle) locate(args json.RawMessage) (string, error) {
	var a struct {
		Repo   string `json:"repo"`
		Symbol string `json:"symbol"`
		Kind   string `json:"kind"`
		Offset int    `json:"offset"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("bad arguments: %w", err)
	}
	kind, ok := normalizeLocateKind(a.Kind)
	if !ok {
		return "", fmt.Errorf("invalid kind %q (want func|class|export|import)", a.Kind)
	}
	if a.Offset < 0 {
		return "", fmt.Errorf("offset must be >= 0, got %d", a.Offset)
	}
	repo, err := o.resolveRepo(a.Repo)
	if err != nil {
		return "", err
	}
	irData, err := liveIR(repo.EffectiveSourceRoot(), repo.FileCap)
	if err != nil {
		return "", err
	}

	keep := func(k string) bool {
		if kind != "" {
			return k == kind
		}
		// A named existence check ("does X exist?") must search EVERY kind, or the
		// tool's "zero-match is definitive" promise breaks for names stored only
		// under an internal kind — notably import_name (the bound name of an
		// import, e.g. readFileSync), which lives nowhere else in the IR. The
		// functions+classes default is a browse-mode convenience (don't dump every
		// import/export on an unfiltered list-all); it has no place gating a
		// specific-name lookup, where there is no dump to avoid.
		if a.Symbol != "" {
			return true
		}
		return k == "function" || k == "class"
	}

	var matches []ir.SymbolLoc
	for _, s := range irData.SymbolLocations() { // deterministically sorted
		if !keep(s.Kind) {
			continue
		}
		if a.Symbol != "" && !symbolMatches(s.Name, a.Symbol) {
			continue
		}
		// Shorten the hash for the wire — same 4-char convention as the CLI map.
		if len(s.Hash) >= 4 {
			s.Hash = s.Hash[:4]
		}
		matches = append(matches, s)
	}

	// total is the full filtered set, independent of offset/cap — a client
	// pages by re-issuing with offset=next_offset until next_offset is absent,
	// using total to know how far it has to go (or that a narrower query would
	// avoid paging entirely).
	total := len(matches)
	page := matches[min(a.Offset, total):]
	// truncated now describes whether THIS page was clipped by locateMatchCap,
	// not (as before offset existed) the whole result set — for an offset=0
	// call, still every prior caller's meaning. A client paging through
	// multiple pages should key off next_offset's presence, not this field,
	// to know when it has reached the end.
	truncated := false
	if len(page) > locateMatchCap {
		page = page[:locateMatchCap]
		truncated = true
	}
	if page == nil {
		page = []ir.SymbolLoc{}
	}
	out := map[string]any{
		"repo":      repo.Name,
		"query":     a.Symbol,
		"count":     len(page),
		"total":     total,
		"offset":    a.Offset,
		"truncated": truncated,
		"symbols":   page,
	}
	if next := a.Offset + len(page); next < total {
		out["next_offset"] = next
	}
	return jsonText(out)
}

// symbolMatches reports whether a symbol name satisfies a locate query: exact
// match, name prefix, or an exact match on the last dotted segment (so "fetch"
// finds the method "Reader.fetch").
func symbolMatches(name, query string) bool {
	if name == query || strings.HasPrefix(name, query) {
		return true
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:] == query
	}
	return false
}

// normalizeLocateKind maps user-facing kind values to internal kind names.
func normalizeLocateKind(k string) (string, bool) {
	switch k {
	case "":
		return "", true
	case "func", "function":
		return "function", true
	case "class", "cls":
		return "class", true
	case "export", "exp":
		return "export", true
	case "import", "imp":
		return "import", true
	default:
		return "", false
	}
}

func (o *Oracle) health(_ json.RawMessage) (string, error) {
	h, err := o.db.Health()
	if err != nil {
		return "", err
	}
	out := map[string]any{
		"server":         "runecho",
		"db_path":        o.dbPath,
		"schema_version": h.SchemaVersion,
		"integrity":      h.Integrity,
		"repo_count":     h.RepoCount,
	}
	// A row that fails to scan must not hide the integrity result already in
	// hand, so the listing is best-effort like doctor's and its failure is
	// reported as repos_error rather than a silently missing field. When it
	// succeeds, repo_count is taken from the same read so the two fields cannot
	// disagree across a concurrent enroll/remove. (A failure of Health()'s own
	// repo count above still returns the error.)
	// ListRepos orders by name — see internal/snapshot/registry.go.
	all, err := o.db.ListRepos()
	if err != nil {
		out["repos_error"] = err.Error()
		return jsonText(out)
	}
	repos := make([]string, len(all))
	for i, r := range all {
		repos[i] = r.Name
	}
	out["repos"] = repos
	out["repo_count"] = len(repos)
	return jsonText(out)
}
