package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inth3shadows/runecho/internal/dirstate"
	"github.com/inth3shadows/runecho/internal/gitutil"
	"github.com/inth3shadows/runecho/internal/indexbuild"
	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
	"github.com/inth3shadows/runecho/internal/store"
	"github.com/inth3shadows/runecho/internal/version"
)

// runRepo dispatches the central-store registry subcommands.
func runRepo(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: runecho-ir repo add|list|rm|reindex|prune|prune-missing ...")
		return ExitError
	}
	switch args[0] {
	case "add":
		return runRepoAdd(args[1:])
	case "list", "ls":
		return runRepoList(args[1:])
	case "rm", "remove":
		return runRepoRemove(args[1:])
	case "reindex":
		return runRepoReindex(args[1:])
	case "prune":
		return runRepoPrune(args[1:])
	case "prune-missing":
		return runRepoPruneMissing(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "runecho-ir repo: unknown subcommand %q\n", args[0])
		return ExitError
	}
}

// runRepoAdd enrolls a repo explicitly. An explicit --name that collides is an
// error (strict); a derived name auto-disambiguates.
func runRepoAdd(args []string) int {
	fs := flag.NewFlagSet("repo add", flag.ContinueOnError)
	name := fs.String("name", "", "repo name (default: derived from path)")
	cap := fs.Int("cap", 0, "max files to index, 0 = unlimited")
	sourceRoot := fs.String("source-root", "", "directory to walk for IR generation (default: same as path; use for bare-repo worktree layouts)")
	noHooks := fs.Bool("no-hooks", false, "skip automatic git hook installation")
	if code, ok := parseSub(fs, args); !ok {
		return code
	}

	root, code := resolveRoot(fs.Args())
	if code != 0 {
		return code
	}
	// A relative --source-root would be stored verbatim and re-resolved against
	// whatever CWD a later reindex runs from — silently walking the wrong tree.
	// Pin it to an absolute path at enroll time (F41/F98).
	if *sourceRoot != "" {
		abs, absErr := filepath.Abs(*sourceRoot)
		if absErr != nil {
			return printErr(fmt.Errorf("resolve --source-root: %w", absErr))
		}
		*sourceRoot = abs
	}
	db, code := mustOpenDB()
	if code != 0 {
		return code
	}
	defer db.Close()

	if existing, err := db.GetRepoByPath(root); err != nil {
		return printErr(err)
	} else if existing != nil {
		fmt.Printf("Already enrolled: %s (id=%d) -> %s\n", existing.Name, existing.ID, existing.Path)
		return 0
	}

	n := *name
	if n == "" {
		var uErr error
		n, uErr = snapshot.UniqueName(db, snapshot.DeriveRepoName(root))
		if uErr != nil {
			return printErr(uErr)
		}
	}
	id, err := db.EnrollRepo(n, root, *sourceRoot, *cap)
	if err != nil {
		return printErr(err)
	}
	// Record the git-common-dir so the guard resolves this repo in O(1) from any
	// worktree (schema V4). Best-effort: a non-git path just defers to lazy backfill.
	if cd, cdErr := gitutil.CommonDir(root); cdErr == nil {
		_ = db.SetRepoCommonDir(id, cd)
	}
	// Read the stored source root back rather than re-deriving EnrollRepo's
	// empty-defaults-to-path rule here, so the displayed value can't drift from it.
	suffix := ""
	if enrolled, err := db.GetRepoByName(n); err == nil && enrolled != nil && enrolled.SourceRoot != root {
		suffix = fmt.Sprintf(" (source-root: %s)", enrolled.SourceRoot)
	}
	fmt.Printf("Enrolled %s (id=%d cap=%d) -> %s%s\n", n, id, *cap, root, suffix)

	// Auto-reindex immediately so the IR is ready without a separate step. A
	// failed initial index must surface in the exit code — "Enrolled" + exit 0
	// with no snapshot behind it is exactly the silent state scripts need to
	// catch (F42). The error itself is already printed by doReindex.
	reindexCode := 0
	enrolled, err2 := db.GetRepoByName(n)
	if err2 == nil && enrolled != nil {
		fmt.Printf("Indexing %s...\n", n)
		if dir, err := runechoDir(); err == nil {
			indexbuild.ReindexOK(buildOptions(dir, enrolled)) // perhaps re-added with another cap
		}
		reindexCode = doReindex(db, enrolled, reindexShort)
	}

	// Auto-install all git hooks unless suppressed.
	if !*noHooks {
		if installed, err := installHooks(root, false); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not install hooks: %v\n", err)
			fmt.Fprintf(os.Stderr, "  Run manually: runecho-ir install\n")
		} else if installed == 0 {
			fmt.Fprintf(os.Stderr, "Warning: no hooks installed (every hook refused; see the reasons above). Fix those, then run: runecho-ir install\n")
		}
	}
	return reindexCode
}

// runRepoList prints all enrolled repos and their indexing state.
func runRepoList(args []string) int {
	db, code := mustOpenDB()
	if code != 0 {
		return code
	}
	defer db.Close()
	repos, err := db.ListRepos()
	if err != nil {
		return printErr(err)
	}
	if len(repos) == 0 {
		fmt.Println("No repos enrolled. Add one: runecho-ir repo add <path>")
		return 0
	}
	// STATUS sits BEFORE path, and path stays the last field. Issue #370's own
	// documented measurement is `repo list | tail -n +3 | awk '{print $NF}'`,
	// so a marker appended to the path makes $NF the marker and destroys every
	// path the command reports. Pinned by TestRepoList_PathStaysTheLastField.
	fmt.Printf("%-24s  %-4s  %-20s  %-6s  %-5s  %-7s  %-7s  %s\n", "NAME", "ID", "LAST-INDEXED", "ERRORS", "CAP", "COVER", "STATUS", "PATH")
	fmt.Println(strings.Repeat("-", 108))
	missing := 0
	for _, r := range repos {
		last := "never"
		if !r.LastIndexed.IsZero() {
			last = r.LastIndexed.Format(time.RFC3339)
		}
		// Coverage = files in the latest snapshot vs supported files seen by the
		// last walk. "-" until a post-V5 reindex has measured the denominator.
		cover := "-"
		if r.SupportedSeen > 0 {
			if latest, err := db.List(r.ID, 1); err == nil && len(latest) == 1 {
				cover = fmt.Sprintf("%.1f%%", snapshot.CoveragePercent(latest[0].FileCount, r.SupportedSeen))
			}
		}
		// Missingness is judged on the EFFECTIVE source root, which is what
		// prune-missing acts on; PATH prints r.Path, which is the enrollment's
		// identity. For a `--source-root` enrollment those differ, so a row can
		// read `missing` against a path that exists. Deliberate: the status must
		// agree with prune-missing or the two commands disagree about what rot
		// is, and the path column must stay the enrollment key.
		status := "ok"
		if rootIsMissing(r.EffectiveSourceRoot()) {
			missing++
			status = "missing"
		}
		fmt.Printf("%-24s  %-4d  %-20s  %-6d  %-5d  %-7s  %-7s  %s\n",
			r.Name, r.ID, last, r.ParseErrors, r.FileCap, cover, status, r.Path)
	}
	// Quiet in the common case (issue #370): the rot is otherwise invisible
	// until it surfaces as an unrelated warning or, since #376, a blocked
	// commit — this is the first point in the workflow where it can be seen
	// before it bites.
	// stderr, not stdout: the table is the command's data, and a footer on
	// stdout adds two lines a `tail -n +3 | awk` reader parses as rows.
	if missing > 0 {
		fmt.Fprintf(os.Stderr, "\n%s\n", missingRootSummary(missing, len(repos)))
	}
	return 0
}

// missingRootSummary is the one-line count of enrollments whose source root is
// gone, shared by `repo list` and `repo reindex --all` so the two always say it
// the same way.
func missingRootSummary(missing, total int) string {
	return fmt.Sprintf("%d of %d enrolled repo(s) have a missing source root — runecho-ir repo prune-missing", missing, total)
}

// runRepoRemove purges a repo and its entire history by name.
func runRepoRemove(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: runecho-ir repo rm <name>")
		return ExitError
	}
	db, code := mustOpenDBVerified() // cascade delete
	if code != 0 {
		return code
	}
	defer db.Close()
	repo, err := db.GetRepoByName(args[0])
	if err != nil {
		return printErr(err)
	}
	if repo == nil {
		fmt.Fprintf(os.Stderr, "No repo named %q\n", args[0])
		return ExitError
	}
	if err := db.PurgeRepo(repo.ID); err != nil {
		return printErr(err)
	}
	removeRefreshLock(repo.ID)
	fmt.Printf("Removed %s (id=%d) and its history.\n", repo.Name, repo.ID)
	return 0
}

// runRepoReindex rebuilds an enrolled repo's IR and records a snapshot.
// Accepts a name, "." (CWD lookup), or --all to reindex every enrolled repo.
func runRepoReindex(args []string) int {
	fs := flag.NewFlagSet("repo reindex", flag.ContinueOnError)
	all := fs.Bool("all", false, "reindex all enrolled repos")
	// --prune is what the installed periodic job passes so history stays bounded
	// without a second scheduled entry. It is a flag rather than shell chaining
	// (`reindex --all && prune`) because the macOS launchd plist runs an argv
	// array with no shell, so a chained command could only be expressed on one
	// of the two platforms. Opt-in either way: a bare `reindex --all` never
	// deletes anything.
	prune := fs.Bool("prune", false, "after reindexing, trim reindex history to --keep per repo")
	keep := fs.Int("keep", defaultPruneKeep, "with --prune: reindex snapshots to keep per repo")
	if code, ok := parseSub(fs, args); !ok {
		return code
	}

	if *all {
		return runRepoReindexAll(*prune, *keep)
	}
	if *prune {
		fmt.Fprintln(os.Stderr, "runecho-ir repo reindex: --prune applies to --all; use `repo prune --repo=<name>` for one repo")
		return ExitError
	}

	if len(fs.Args()) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: runecho-ir repo reindex <name|.> [--all]")
		return ExitError
	}

	db, code := mustOpenDB()
	if code != 0 {
		return code
	}
	defer db.Close()

	arg := fs.Args()[0]
	var repo *snapshot.Repo
	var err error

	if arg == "." || filepath.IsAbs(arg) {
		root, rcode := resolveRoot(fs.Args())
		if rcode != 0 {
			return rcode
		}
		r, _, ok := db.ResolveRepo(root)
		if !ok {
			fmt.Fprintf(os.Stderr, "No repo enrolled at %q — run: runecho-ir repo add .\n", root)
			return ExitError
		}
		repo = r
	} else {
		repo, err = db.GetRepoByName(arg)
		if err != nil {
			return printErr(err)
		}
		if repo == nil {
			fmt.Fprintf(os.Stderr, "No repo named %q\n", arg)
			return ExitError
		}
	}

	mode := reindexNamed
	if arg == "." { // what the git hooks run
		mode = reindexUnattended
		if pausedReindex(repo) {
			fmt.Fprintln(os.Stderr, pausedSummary([]string{repo.Name}))
			return ExitOK
		}
	}
	return doReindex(db, repo, mode)
}

// runRepoReindexAll reindexes every enrolled repo in sequence. With prune set
// it then trims reindex history to keepN per repo — this is the shape the
// installed hourly job runs, so the store stays bounded without a second
// scheduled entry.
func runRepoReindexAll(prune bool, keepN int) int {
	// First, before anything writes: when stdout is the scheduled log and it is
	// over the cap, this run's output (and the next spawn's) moves on (#554).
	rotateScheduledLog()
	return runStoreUpgrade(true, prune, keepN)
}

func runStoreUpgrade(sweep, prune bool, keepN int) int {
	dir, err := runechoDir()
	if err != nil {
		return printErr(err)
	}
	result, err := snapshot.Upgrade(filepath.Join(dir, "history.db"), sweep)
	if err != nil {
		return printErr(err)
	}
	if result.Warning != "" {
		fmt.Fprintln(os.Stderr, "Warning: store upgraded:", result.Warning)
	}
	// The explicit command reindexes even with nothing pending: an earlier run
	// may have been stopped between the upgrade and the end of its reindex, and
	// repeating a finished one is cheap.
	switch {
	case result.Upgraded:
		fmt.Println("Store upgraded. Reindexing all enrolled repos.")
	case !sweep:
		fmt.Println("Store upgrade: nothing pending. Reindexing all enrolled repos.")
	}

	db, code := mustOpenDBVerified() // the hourly sweep: doubles as the periodic integrity check
	if code != 0 {
		return code
	}
	defer db.Close()

	repos, err := db.ListRepos()
	if err != nil {
		return printErr(err)
	}
	if len(repos) == 0 {
		fmt.Println("No repos enrolled.")
		return ExitOK
	}

	// Enrollments whose root is gone (deleted worktrees, mostly) are skipped
	// with one summary line instead of one error each per hour: they were
	// 194k of one log's 337k lines (#554). Same ENOENT-only predicate as
	// `repo list` and prune-missing; an unreadable or non-directory root still
	// goes through doReindex and still errors. They leave the exit code alone:
	// a tombstone is enrollment hygiene that `repo list` reports, not a reindex
	// that failed. They are never purged here (see runRepoPruneMissing).
	exitCode := ExitOK
	missing := 0
	var paused []string
	for i := range repos {
		if rootIsMissing(repos[i].EffectiveSourceRoot()) {
			missing++
			continue
		}
		if pausedReindex(&repos[i]) {
			paused = append(paused, repos[i].Name)
			continue
		}
		if c := doReindex(db, &repos[i], reindexUnattended); c != 0 {
			exitCode = c
		}
	}
	if len(paused) > 0 {
		fmt.Fprintln(os.Stderr, pausedSummary(paused))
	}
	if missing > 0 {
		fmt.Fprintln(os.Stderr, missingRootSummary(missing, len(repos)))
	}
	// Every root gone at once is not hygiene: it is what an unmounted volume
	// looks like, and the run reindexed nothing. Do not let it pass as healthy.
	if missing == len(repos) {
		fmt.Fprintln(os.Stderr, "Error: no enrolled repo could be reindexed — every source root is missing (is a volume unmounted?)")
		exitCode = ExitError
	}

	if prune {
		// Prune even when some repo failed to reindex: retention is about rows
		// already in the store, and skipping it on an unrelated failure is how a
		// store quietly resumes growing. Never VACUUM here — that rewrites the
		// whole file and has no business running on an hourly timer.
		n, err := db.PruneReindexSnapshots(0, keepN)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: prune after reindex failed: %v\n", err)
		} else if n > 0 {
			fmt.Printf("Pruned %d reindex snapshot(s) (keep=%d).\n", n, keepN)
		}
		if dir, err := runechoDir(); err == nil {
			indexbuild.Prune(dir)
		}
	}
	return exitCode
}

// doReindex is the shared reindex implementation: builds IR, saves ir.json,
// stores a snapshot, and updates the repo's last-indexed timestamp.
func doReindex(db *snapshot.DB, repo *snapshot.Repo, mode reindexMode) int {
	srcRoot := repo.EffectiveSourceRoot()
	// Say what is actually wrong. Left to buildIR, a vanished enrolled root
	// reads "path does not exist ... (expected a root directory or a subcommand
	// — see --help)", wording meant for a mistyped CLI argument (#554).
	if rootIsMissing(srcRoot) {
		fmt.Fprintf(os.Stderr, "Error: source root of %s does not exist: %q (if it was removed for good: runecho-ir repo prune-missing)\n", repo.Name, srcRoot)
		return ExitError
	}
	// Hold the E6 refresh lock across the whole build→save→snapshot: buildIR reads
	// the existing ir.json for incremental reuse, so a concurrent PostToolUse hook
	// that also load-modify-saves ir.json would otherwise lose (or be lost to) this
	// reindex — exactly what CLAUDE.md tells the user to run on staleness (#137).
	// Mirrors the hook, which holds the same lock across its own generate→save.
	exitCode, tooSlow := 0, false
	limit := cliGenerateTimeout()
	withRepoRefreshLock(repo.ID, func() {
		first := limit
		if first == 0 {
			first = reindexLimit
		}
		irData, stats, code, err := tryBuildIR(srcRoot, repo.FileCap, first)
		if errors.Is(err, context.DeadlineExceeded) && limit == 0 && mode != reindexShort && store.CanLock {
			tooSlow = true
			return
		}
		if err != nil {
			code = printErr(err)
		}
		if code != 0 {
			exitCode = code
			return
		}
		if err := irData.Save(filepath.Join(srcRoot, ".ai", "ir.json")); err != nil {
			exitCode = printErr(fmt.Errorf("save ir.json: %w", err))
			return
		}
		// Dedup: an unchanged tree touches the existing snapshot's timestamp
		// instead of writing an identical copy of every file/symbol/ref row
		// (#351). TouchRepo below still runs either way — see its comment.
		id, wrote, err := db.SaveReindexSnapshot(repo.ID, "", srcRoot, irData)
		if err != nil {
			exitCode = printErr(err)
			return
		}
		// Unconditional, in BOTH branches: repos.last_indexed is what the
		// staleness path and the coverage counters read, and a repo whose
		// content simply did not change this tick is fully current — recording
		// it as anything else would be a lie the guard acts on.
		if err := db.TouchRepo(repo.ID, time.Now(), stats.ParseErrors, stats.SupportedSeen); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to record index time: %v\n", err)
		}
		short := irData.RootHash
		if len(short) > 12 {
			short = short[:12]
		}
		if wrote {
			fmt.Printf("Reindexed %s: snapshot id=%d files=%d root_hash=%s...%s\n",
				repo.Name, id, len(irData.Files), short, coverageSuffix(stats))
		} else {
			fmt.Printf("Unchanged %s: snapshot id=%d files=%d root_hash=%s (touched)%s\n",
				repo.Name, id, len(irData.Files), short, coverageSuffix(stats))
		}
		if dir, err := runechoDir(); err == nil {
			indexbuild.ReindexOK(buildOptions(dir, repo))
		}
	})
	if tooSlow {
		return longReindex(repo, mode)
	}
	return exitCode
}

// reindexMode is who asked for a reindex, which decides what happens when it
// does not finish within the default limit.
type reindexMode int

const (
	reindexShort      reindexMode = iota // `repo add`: fail, someone is waiting
	reindexNamed                         // `repo reindex <name>`: a longer build
	reindexUnattended                    // the schedule and the git hooks: the same, but not while paused
)

// reindexLimit is a reindex's first limit when the environment sets none.
// Changed only in tests.
var reindexLimit = ir.DefaultGenerateTimeout

// longReindex finishes a reindex that ran out of time under the refresh lock
// with the build the edit hook uses (#580). It has minutes, and edits do not wait
// for the slow part.
func longReindex(repo *snapshot.Repo, mode reindexMode) int {
	dir, err := runechoDir()
	if err != nil {
		return printErr(err)
	}
	if mode == reindexNamed {
		fmt.Printf("Indexing %s takes longer than %s; continuing without holding up edits...\n", repo.Name, reindexLimit)
	}
	opts := buildOptions(dir, repo)
	opts.Unattended = mode == reindexUnattended
	result, detail := indexbuild.Reindex(opts)
	switch result {
	case indexbuild.Built:
		fmt.Printf("Reindexed %s: finished by the longer build\n", repo.Name)
		return ExitOK
	case indexbuild.Busy:
		fmt.Fprintf(os.Stderr, "Another build of %s is already running; not reindexed\n", repo.Name)
		if mode == reindexUnattended {
			return ExitOK
		}
		return ExitError
	case indexbuild.RootGone:
		return printErr(fmt.Errorf("source root of %s went away during the build: %q", repo.Name, opts.Root))
	}
	return printErr(fmt.Errorf("reindex %s: %s: %s", repo.Name, result, detail))
}

func buildOptions(storeDir string, repo *snapshot.Repo) indexbuild.Options {
	return indexbuild.Options{StoreDir: storeDir, Repo: repo.Name, Root: repo.EffectiveSourceRoot(), Release: version.Version}
}

// pausedReindex reports whether repo's unattended reindexes are paused because
// the longer build keeps failing too. A limit set by hand replaces that build,
// so its failures say nothing.
func pausedReindex(repo *snapshot.Repo) bool {
	if limit, _ := ir.ParseTimeout(os.Getenv(ir.TimeoutEnv)); limit != 0 {
		return false
	}
	dir, err := runechoDir()
	return err == nil && indexbuild.SkipReindex(buildOptions(dir, repo))
}

func pausedSummary(names []string) string {
	return fmt.Sprintf("%d repo(s) skipped, retried once a day after repeated failures: %s — to try now: runecho-ir repo reindex <name>",
		len(names), strings.Join(names, ", "))
}

// defaultPruneKeep is how many "reindex" snapshots per repo `repo prune` keeps.
//
// Derived from snapshot.DefaultChurnWindow, the default depth of the only readers
// that walk history by count: `runecho-ir churn` and truth-trail's churn section
// (db.List, all labels). Prune deletes a row only when keep newer reindex rows
// exist, so at rest nothing in the newest N of any label is touched.
//
// The +2 is headroom, not a guarantee. Reindex rows come from the hourly job and
// from the post-commit/merge/checkout hooks, so a burst of commits can turn the
// window over in minutes, and a churn run that overlaps a prune (or an auto
// snapshot roll) can lose a row it already listed. Diff then fails with
// ErrSnapshotGone rather than reading the missing id as empty (an error, not a
// wrong answer), and Churn re-lists once; diff/map --since do not retry. The
// headroom only makes the prune case rarer. A consistent read view is #445.
//
// diff --since=<label>, map --since=, truth-trail's baseline, the guard and MCP
// status resolve only the newest snapshot. `diff <id-a> <id-b>` (CLI and MCP)
// accepts any id; one older than the retained window fails with "not found".
//
// Count-based rather than age-based on purpose: churn counts snapshots, so an
// age rule would silently shrink a quiet repo's usable window for a reason
// unrelated to what anything actually reads.
const defaultPruneKeep = snapshot.DefaultChurnWindow + 2

// runRepoPrune trims "reindex" snapshot history to the newest --keep per repo.
// Other labels are never touched — see pruneReindexWhere for why.
func runRepoPrune(args []string) int {
	fs := flag.NewFlagSet("repo prune", flag.ContinueOnError)
	keep := fs.Int("keep", defaultPruneKeep, "reindex snapshots to keep per repo")
	repoName := fs.String("repo", "", "prune only this repo (default: every enrolled repo)")
	dryRun := fs.Bool("dry-run", false, "report what would be deleted, delete nothing")
	vacuum := fs.Bool("vacuum", false, "VACUUM the store afterwards to return freed space to the filesystem")
	if code, ok := parseSub(fs, args); !ok {
		return code
	}
	if *keep < 1 {
		fmt.Fprintf(os.Stderr, "runecho-ir repo prune: --keep must be >= 1, got %d\n", *keep)
		return ExitError
	}

	db, code := mustOpenDBVerified() // bulk delete (and optional VACUUM)
	if code != 0 {
		return code
	}
	defer db.Close()

	// repoID 0 means "every repo" to the store layer.
	var repoID int64
	scope := "all repos"
	if *repoName != "" {
		repo, err := db.GetRepoByName(*repoName)
		if err != nil {
			return printErr(err)
		}
		if repo == nil {
			fmt.Fprintf(os.Stderr, "No repo named %q\n", *repoName)
			return ExitError
		}
		repoID = repo.ID
		scope = repo.Name
	}

	if *dryRun {
		n, err := db.CountPruneReindexCandidates(repoID, *keep)
		if err != nil {
			return printErr(err)
		}
		fmt.Printf("Would prune %d reindex snapshot(s) from %s (keep=%d). Nothing deleted.\n", n, scope, *keep)
		return ExitOK
	}

	n, err := db.PruneReindexSnapshots(repoID, *keep)
	if err != nil {
		return printErr(err)
	}
	fmt.Printf("Pruned %d reindex snapshot(s) from %s (keep=%d).\n", n, scope, *keep)

	if *vacuum {
		// Deleting rows frees pages inside the file; only VACUUM hands them back
		// to the filesystem. On a multi-gigabyte store this rewrites every live
		// page and takes a while — which is exactly why it is opt-in.
		fmt.Println("Vacuuming (rewrites the whole store; this can take a while)...")
		if err := db.Vacuum(); err != nil {
			return printErr(err)
		}
		// VACUUM's output sits in the WAL until checkpointed; a reader in another
		// process can block that, and then the disk space has not come back yet.
		ok, err := db.TruncateWAL()
		switch {
		case err != nil:
			fmt.Fprintf(os.Stderr, "Warning: vacuum complete, but the WAL checkpoint failed: %v\n", err)
		case !ok:
			fmt.Fprintln(os.Stderr, "Warning: vacuum complete, but another process was using the store, so the WAL was")
			fmt.Fprintln(os.Stderr, "not truncated yet. It is reclaimed after the next couple of store writes (a reindex")
			fmt.Fprintln(os.Stderr, "or commit hook); with no scheduled job and no commits it stays until then.")
		default:
			fmt.Println("Vacuum complete.")
		}
	}
	return ExitOK
}

// rootIsMissing reports whether root is definitively gone: only a real
// os.ErrNotExist counts. A permission error or an I/O error on a flaky mount
// is NOT evidence the repo is gone, so those report false — treating them as
// missing is how --yes would delete something real. Shared by
// runRepoPruneMissing, runRepoList, runRepoReindexAll (which skips these, #554)
// and doReindex (which errors on them), so "missing" cannot mean two different
// things between the commands (issue #370: the rot must be visible in
// `repo list` in exactly the same terms prune-missing acts on).
func rootIsMissing(root string) bool {
	return dirstate.IsGone(root)
}

// Thin over dirstate.IsGone (#386): the destructive posture, ENOENT only. Kept
// as a named local so the two call sites read in prune-missing's own vocabulary.

// runRepoPruneMissing lists — or with --yes purges — enrolled repos whose
// source root no longer exists on disk.
//
// List-only by default, and deliberately with no heuristic to make it
// automatic. A stat() miss means "not there right now", which is also what an
// unmounted external drive, a detached network share, or a temporarily moved
// checkout looks like. Purging a repo's entire history on one failed stat is
// unrecoverable, so the decision stays with a human who can read the printed
// paths and recognise them. There is deliberately no age or streak threshold:
// a drive that has been unplugged for a month is still not gone.
//
// This is never wired into `reindex --all`, cron, or launchd for the same
// reason.
//
// It is not, despite appearances, a fix for snapshot growth. doReindex already
// refuses a vanished root before any snapshot is written, so these repos are
// dead weight, not a source of junk rows; since #554 `reindex --all` skips them
// with one summary line rather than an error each per hour.
func runRepoPruneMissing(args []string) int {
	fs := flag.NewFlagSet("repo prune-missing", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "actually purge the listed repos and their history")
	if code, ok := parseSub(fs, args); !ok {
		return code
	}

	db, code := mustOpenDBVerified() // bulk delete
	if code != 0 {
		return code
	}
	defer db.Close()

	repos, err := db.ListRepos()
	if err != nil {
		return printErr(err)
	}

	var missing []snapshot.Repo
	for i := range repos {
		if rootIsMissing(repos[i].EffectiveSourceRoot()) {
			missing = append(missing, repos[i])
		}
	}

	if len(missing) == 0 {
		fmt.Println("No enrolled repos have a missing source root.")
		return ExitOK
	}

	for _, r := range missing {
		fmt.Printf("%s (id=%d) -> %s [missing]\n", r.Name, r.ID, r.EffectiveSourceRoot())
	}

	if !*yes {
		fmt.Printf("\n%d of %d enrolled repo(s) have a missing source root. Nothing deleted.\n", len(missing), len(repos))
		reportOrphanLocks(repos)
		fmt.Println("Re-run with --yes to purge them and their history — only once you have")
		fmt.Println("read the paths above and confirmed they are gone for good, not on an")
		fmt.Println("unmounted drive or a detached share.")
		return ExitOK
	}

	purged := 0
	for _, r := range missing {
		// PurgeRepo is the existing, orphan-tested whole-repo funnel that
		// `repo rm` uses; no new delete path is introduced here.
		if err := db.PurgeRepo(r.ID); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not purge %s (id=%d): %v\n", r.Name, r.ID, err)
			continue
		}
		removeRefreshLock(r.ID)
		purged++
	}
	fmt.Printf("Purged %d of %d missing repo(s) and their history.\n", purged, len(missing))
	// Sweep the backlog #382 left behind (#384). Done here rather than at Open
	// because prune-missing is human-triggered and already the command that
	// deletes: a sweep on every command would write to the store dir on a path
	// nothing currently touches. The id set is re-read AFTER the purges above so
	// the locks of repos just purged count as orphans too.
	if repos, err := db.ListRepos(); err == nil {
		if orphans, err := orphanRefreshLocks(liveRepoIDs(repos)); err == nil && len(orphans) > 0 {
			fmt.Printf("Swept %d orphaned E6 refresh lock(s).\n", sweepRefreshLocks(orphans))
		}
	}
	if purged != len(missing) {
		return ExitError
	}
	return ExitOK
}

// reportOrphanLocks prints the orphaned-E6-lock count on a dry-run
// prune-missing, matching what #382 did for enrolment rot: invisible rot is
// what lets it grow (#384). Silent when there is nothing to say, and silent on
// any error — this is a hygiene note attached to another command's output, not
// a result that command should fail on.
func reportOrphanLocks(repos []snapshot.Repo) {
	orphans, err := orphanRefreshLocks(liveRepoIDs(repos))
	if err != nil || len(orphans) == 0 {
		return
	}
	fmt.Printf("%d orphaned E6 refresh lock(s) in the store dir — swept by the same --yes run.\n", len(orphans))
}
