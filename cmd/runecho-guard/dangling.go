package main

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/inth3shadows/runecho/internal/gitutil"
	"github.com/inth3shadows/runecho/internal/guard"
	"github.com/inth3shadows/runecho/internal/snapshot"
)

// E1 dangling-refs: warn when an edit removes a symbol definition that other
// files still reference. The mirror of the additive hallucination check — that
// one asks "this symbol doesn't exist", this one asks "this symbol still has
// callers". Read-only against the latest snapshot's V6 refs index, ask-posture,
// and gated OFF by default so the behavior is dogfooded before becoming default
// (same discipline as C3 learned-allow and the E6 auto-fresh gate).

// maxDanglingReferrers caps how many referrer paths are listed per symbol in the
// ask message — enough to be actionable without flooding the prompt.
const maxDanglingReferrers = 5

// danglingEnabled reports whether E1 checking is on (RUNECHO_GUARD_DANGLING=1).
// When unset, the whole E1 path is skipped — no extra store read, no behavior
// change — so it is inert until explicitly enabled for dogfooding.
func danglingEnabled() bool { return os.Getenv("RUNECHO_GUARD_DANGLING") == "1" }

// droppedImportEnabled reports whether the dropped-import check is on
// (RUNECHO_GUARD_DROPPED_IMPORT=1). Same dogfood-first discipline as E1: inert
// until explicitly enabled, so it can be exercised before becoming default.
func droppedImportEnabled() bool { return os.Getenv("RUNECHO_GUARD_DROPPED_IMPORT") == "1" }

// danglingWarning is one removed definition that is still referenced elsewhere.
type danglingWarning struct {
	Symbol    string
	Referrers []string // repo-relative paths other than the edited file (capped)
}

// hookOldText returns the text being REMOVED by the given tool — the inverse of
// hookText. For Edit it is old_string; for MultiEdit, every edit's old_string
// concatenated. Write is handled by the caller (it has no old_string; the
// pre-edit on-disk file is the authority) and yields "" here.
func hookOldText(toolName, oldString string, edits []editOp) string {
	switch toolName {
	case "Edit":
		return oldString
	case "MultiEdit":
		var parts []string
		for _, e := range edits {
			if e.OldString != "" {
				parts = append(parts, e.OldString)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// deletedDefs returns the top-level definitions present in oldText but absent
// from newText — the symbols this edit removes. A name in both is an in-place
// redefinition (signature edit, move within the hunk), not a deletion, and is
// excluded. Returns nil (and does no work) when oldText defines nothing, so the
// common no-deletion edit short-circuits before any caller touches the store.
func deletedDefs(lang guard.Lang, oldText, newText string) []string {
	old := defSet(lang, oldText)
	if len(old) == 0 {
		return nil
	}
	kept := defSet(lang, newText)
	var out []string
	for d := range old {
		if _, ok := kept[d]; !ok {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// defSet extracts the top-level definition names from text into a set, using the
// same extractor (and therefore the same symbol granularity) as the additive
// check's addInFileDefs.
func defSet(lang guard.Lang, text string) map[string]struct{} {
	m := make(map[string]struct{})
	for _, d := range guard.ExtractDefs(lang, guard.TextToAddedLines(text)) {
		m[d] = struct{}{}
	}
	return m
}

// openLatestSnapshot opens the central store, resolves the repo containing
// dir, and returns its latest snapshot ID plus the edited file's self-path
// (for self-exclusion) — the shared preamble for every deletion/definition-
// side check (checkDanglingRefs). ok=false on any failure;
// the caller returns no warnings (fail-open, never a false block).
//
// degraded distinguishes the two flavors of ok=false so a store-level failure is
// not silently indistinguishable from a clean pass (#138). It is true when the
// store EXISTS but could not be read — OpenFast failed (including
// snapshot.ErrSchemaNewer, the binary-older-than-store case that was the F84
// known gap), or db.List failed — and false for the legitimate "nothing to check"
// states (runecho not installed, store never created, repo unenrolled, no snapshot
// yet). The callers fold a true degraded into their queryErrs count, so a transient
// sqlite/disk error — or a schema-newer store — during an E1 check surfaces as a
// degraded advisory under strict mode instead of reading as a clean pass.
func openLatestSnapshot(dir, filePath string) (db *snapshot.DB, snapID int64, self string, ok, degraded bool, pending error) {
	storeDir, err := runechoDir()
	if err != nil {
		return nil, 0, "", false, false, nil // runecho not configured here — nothing to check
	}
	dbPath := filepath.Join(storeDir, "history.db")
	if _, err := os.Stat(dbPath); err != nil {
		return nil, 0, "", false, false, nil // store never created — nothing to check
	}
	// OpenFast skips the on-open integrity scan — this fires only on
	// deletion/definition edits, but still on a latency-sensitive path;
	// integrity is the writer's job.
	db, err = snapshot.OpenFast(dbPath)
	if errors.Is(err, snapshot.ErrUpgradePending) {
		return nil, 0, "", false, true, err
	}
	if err != nil {
		// Store exists but won't open (corruption, lock, or ErrSchemaNewer): a real
		// failure to check, not an absence of anything to check — count as degraded.
		return nil, 0, "", false, true, nil
	}
	repo, _, resolved := db.ResolveRepo(dir)
	if !resolved {
		db.Close()
		return nil, 0, "", false, false, nil // repo unenrolled — nothing to check
	}
	snaps, err := db.List(repo.ID, 1)
	if err != nil {
		db.Close()
		return nil, 0, "", false, true, nil // store query failed — could not check
	}
	if len(snaps) == 0 {
		db.Close()
		return nil, 0, "", false, false, nil // no snapshot yet — nothing to check
	}
	return db, snaps[0].ID, repoRelPath(filePath), true, false, nil
}

// checkDanglingRefs returns one warning per deleted def that is still referenced
// by a file OTHER than the one being edited, per the latest snapshot's refs
// index. The self-exclusion is the key false-positive killer: deleting a def
// together with its only (same-file) uses is legitimate and stays silent; only a
// cross-file referrer is the real "you'll break callers" signal.
//
// Fail-open everywhere: a missing store, unenrolled repo, no snapshot, or any
// query error yields no warning, never a false block. An empty deleted set
// short-circuits before opening the store. queryErrs counts checks that could not
// run to completion: each per-symbol store query that failed, plus 1 when the store
// itself could not be opened/queried (openLatestSnapshot degraded — #138). A caller
// must not read a zero-warning result as a definitive clean pass when queryErrs > 0
// (the hook surfaces that under strict mode as an advisory instead of staying silent
// — a transient store error, or a schema-newer store, must not look clean).
func checkDanglingRefs(dir, filePath string, deleted []string) (warns []danglingWarning, queryErrs int, pending error) {
	if len(deleted) == 0 {
		return nil, 0, nil
	}
	db, snapID, self, ok, degraded, pending := openLatestSnapshot(dir, filePath)
	if !ok {
		if degraded {
			// Store-level failure (unreadable store, failed List, schema-newer):
			// the check could not run at all — count it so zero warnings does not
			// read as a clean pass (#138), mirroring the per-symbol queryErrs below.
			return nil, 1, pending
		}
		return nil, 0, nil
	}
	defer db.Close()

	for _, d := range deleted {
		paths, err := db.RefsToName(snapID, d)
		if err != nil {
			queryErrs++
			continue // fail-open for this symbol, keep checking the rest
		}
		others := excludeSelf(paths, self)
		if len(others) > 0 {
			if len(others) > maxDanglingReferrers {
				others = others[:maxDanglingReferrers]
			}
			warns = append(warns, danglingWarning{Symbol: d, Referrers: others})
		}
	}
	return warns, queryErrs, nil
}

// repoRelPath renders filePath in the same form the refs index stores file paths
// (repo-relative, forward-slash, NFC-normalized — see ir.normalizePath). It uses
// the edited file's own worktree top as the base: a file's path relative to its
// worktree top matches its path relative to the enrolled source root (worktrees
// share the tree layout), so self-exclusion works even across linked worktrees —
// the cross-worktree footgun that bit E6. Returns "" if the base can't be
// resolved, which simply disables self-exclusion for this call.
func repoRelPath(filePath string) string {
	top, err := gitutil.TopLevel(filepath.Dir(filePath))
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(top, filePath)
	if err != nil {
		return ""
	}
	return norm.NFC.String(strings.TrimPrefix(filepath.ToSlash(rel), "./"))
}

// excludeSelf returns paths with self removed. When self is "" (base unresolved)
// nothing is excluded — the safe-but-noisier direction (a possible self-only
// false warn) over silently dropping a real cross-file referrer.
func excludeSelf(paths []string, self string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if self != "" && p == self {
			continue
		}
		out = append(out, p)
	}
	return out
}

// firedChecks names which checks produced a finding on one edit. It exists
// because three checks — file-scope, same-repo qualified and dependency
// qualified — USED TO append into the SAME []Violation slice the additive
// check fills, so by the time the reason was built the origin was gone. They
// were therefore all logged as "violations", which made their own
// false-positive rate unmeasurable by construction and blended up to four
// checks into the one number the default-on check is judged by (#268).
//
// #269 removed that merge entirely (the shared "not found in the indexed
// code" / "unresolved symbol(s)" header those three inherited from it was
// factually false for all of them — see writeCheckSection and its call sites
// in runHookMode/runArgs). firedChecks stays regardless: it is still the only
// record that a non-additive check fired, and every downstream consumer
// (askReason, anyNonViolation below, decision logging) reads it rather than
// re-deriving provenance from slice membership.
//
// Populate every field from the per-check result. recv-method and var-type
// still DO append into `violations` (their "not found" header is accurate),
// so reading their flags back off that slice would still be the exact bug
// this type exists to stop for those two.
type firedChecks struct {
	Violations bool // the additive hallucination check (guard.Run)
	FileScope  bool
	Qualified  bool
	DepsGo     bool
	Dangling   bool
	Dropped    bool
	CallShape  bool
	RecvMethod bool
	VarType    bool
	Lint       bool
}

// anyNonViolation reports every check EXCEPT the additive one, so the
// clean-path gate can read `len(violations) == 0 && !fired.anyNonViolation()`
// in both runHookMode and runArgs (pre-commit).
//
// Before #269, file-scope/qualified/deps-go ALSO appended into `violations`,
// so `len(violations)` already covered them and these three flags were
// redundant to the gate — deliberate belt-and-braces, there to survive either
// half of the gate being wrong. #269 removed that append (see the type
// comment above), so as of that change these three are the ONLY record their
// check fired: `len(violations)` no longer sees them, full stop. Do NOT
// delete a `fired.FileScope`/`fired.Qualified`/`fired.DepsGo` assignment
// believing `len(violations)` still has it covered — it does not, and doing
// so silently turns a real ask into a silent defer for that check. That is
// not a mislabelled log line — a silently dropped ask is the guard's worst
// failure mode, which is exactly why these fixtures (and bench/hookmutate's
// qualified/provenance, deps-go/provenance, filescope/flag-gate entries) pin
// the flag assignments directly rather than trusting a slice length.
//
// The other three fields here (dangling, dropped, call-shape) were
// never merged into `violations` at all — this has always been their only
// record.
//
// Violations is deliberately absent from this method: it is the one field
// genuinely redundant with `len(violations)`, since `fired.Violations` is
// assigned from that same length one line above where firedChecks is built.
func (f firedChecks) anyNonViolation() bool {
	return f.FileScope || f.Qualified || f.DepsGo ||
		f.Dangling || f.Dropped || f.CallShape || f.RecvMethod || f.VarType || f.Lint
}

// askReason names the decision-log reason for an ask so the dogfood stream is
// greppable by which check(s) fired. Joins the active checks with '+' so any
// combination is represented (e.g. "violations+dropped-import").
//
// The three checks added in #268 are ordered immediately after "violations"
// because they are the same family (a name that does not resolve). Inserting
// them there rather than appending keeps every pre-existing compound string
// byte-identical, so a bucket that does not involve them is comparable across
// the change; one that does is not, and cannot be made so.
func askReason(f firedChecks) string {
	parts := f.firedNames()
	if len(parts) == 0 {
		return "violations"
	}
	return strings.Join(parts, "+")
}

// firedNames returns the names of the checks that fired, in checkOrder's
// canonical order. Extracted from askReason (#267) so that askReason's log
// reason and firedGates' user-facing remedy list read ONE list rather
// than two hand-kept-in-sync copies: a twelfth check added to only one of them
// would be logged but left with no remedy named, or the reverse, and neither
// failure is visible in any single test.
//
// askReason's own output stays byte-identical by construction — this is the
// same loop over the same ordered pairs, with only the join lifted out — which
// matters because #330 freezes decisionRecord.Reason's format.
func (f firedChecks) firedNames() []string {
	var parts []string
	for _, e := range []struct {
		on   bool
		name string
	}{
		{f.Violations, "violations"},
		{f.FileScope, "file-scope"},
		{f.Qualified, "qualified"},
		{f.DepsGo, "deps-go"},
		{f.Dangling, "dangling"},
		{f.Dropped, "dropped-import"},
		{f.CallShape, "call-shape"},
		{f.RecvMethod, "recv-method"},
		{f.VarType, "var-type"},
		{f.Lint, "lint"},
	} {
		if e.on {
			parts = append(parts, e.name)
		}
	}
	return parts
}

// wholeFileText reads filePath's current on-disk (pre-edit) content, capped at
// maxInFileBytes — the pre-edit side of a Write, the only record of what a
// wholesale Write removes.
//
// definitive distinguishes WHY the text came back empty, because the two
// causes need opposite treatment downstream. A missing file (new file being
// created) means "nothing was there before", so "" is the complete answer
// (definitive=true). An existing file that is unreadable or exceeds the cap
// means the pre-edit state is unknown: treating that "" as ground truth would
// run the checks against a fabricated empty old text and silently find
// nothing, so the caller classifies them Unknown instead (definitive=false).
func wholeFileText(filePath string) (text string, definitive bool) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", os.IsNotExist(err)
	}
	if len(data) > maxInFileBytes {
		return "", false
	}
	return string(data), true
}
