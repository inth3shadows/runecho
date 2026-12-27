package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/inth3shadows/runecho/internal/gitutil"
	"github.com/inth3shadows/runecho/internal/snapshot"
	"github.com/inth3shadows/runecho/internal/store"
)

// runechoDir is the package-local alias to the shared store helper.
func runechoDir() (string, error) { return store.RunechoDir() }

// storeCheckMaxAge bounds how long the CLI trusts a passed quick_check before
// paying for another (~3 s on a ~0.9 GiB store). The background reindex after
// each commit usually absorbs it, so detection reaches every install about
// daily even without the hourly job.
const storeCheckMaxAge = 24 * time.Hour

// mustOpenDB opens the central snapshot store (~/.runecho/history.db) for reads
// and incremental writes. It skips the whole-file integrity scan (#441) unless
// snapshot.NeedsCheck says the last pass is stale or found damage — so a
// corrupt store fails here, loudly, until it is repaired or restored, and the
// first command after a restore clears the finding. Anything that copies the
// store, bulk-deletes from it, or is the periodic sweep uses mustOpenDBVerified.
// History is centralized so the oracle serves all enrolled repos from one store;
// the working ir.json stays repo-local.
func mustOpenDB() (*snapshot.DB, int) {
	return openCentralStore(func(path string) (*snapshot.DB, error) {
		if !snapshot.NeedsCheck(path, storeCheckMaxAge) {
			return snapshot.OpenFast(path)
		}
		db, err := snapshot.Open(path)
		if errors.Is(err, snapshot.ErrIntegrityFailed) {
			return nil, fmt.Errorf("%w — restore %s from a backup (default: %s), then re-run; the first passing command clears this",
				err, path, snapshot.DefaultBackupPath(path))
		}
		if _, recorded := snapshot.CorruptFinding(path); err != nil && !recorded && !errors.Is(err, snapshot.ErrSchemaNewer) && !errors.Is(err, snapshot.ErrUpgradePending) {
			// The check could not run (a lock, an I/O hiccup) on a store with
			// no recorded damage: that says nothing about it, so don't fail the
			// command. With damage recorded, fail rather than write into it.
			return snapshot.OpenFast(path)
		}
		return db, err
	})
}

// mustOpenDBVerified opens the store with the full PRAGMA quick_check
// (snapshot.Open). Rule: checked = destructive, copies the store, or the
// periodic sweep — backup, prune, prune-missing, repo rm, reindex --all. A failed
// check is recorded, and every later mustOpenDB re-checks until one passes.
func mustOpenDBVerified() (*snapshot.DB, int) { return openCentralStore(snapshot.Open) }

func openCentralStore(open func(string) (*snapshot.DB, error)) (*snapshot.DB, int) {
	dir, err := runechoDir()
	if err != nil {
		return nil, printErr(err)
	}
	// 0700: the central store aggregates paths, filenames, and symbol names across
	// every enrolled repo; keep other local users out of it on a shared host. The
	// dir mode gates traversal, so it also covers history.db and its WAL/SHM
	// sidecars without per-file chmod. (Only newly-created dirs are affected.)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, printErr(fmt.Errorf("create %s: %w", dir, err))
	}
	db, err := open(filepath.Join(dir, "history.db"))
	if err != nil {
		return nil, printErr(fmt.Errorf("open snapshot DB: %w", err))
	}
	return db, 0
}

// resolveRepoForWrite returns the enrolled repo for root, auto-enrolling on first
// write (snapshot). 3-tier resolution (common-dir → top-level → worktree shim)
// finds an already-enrolled repo from any worktree, preventing duplicate
// enrollments. When truly new, enroll at the git top-level path (canonical).
// Returning the full repo lets callers apply its FileCap when generating IR.
func resolveRepoForWrite(db *snapshot.DB, root string) (*snapshot.Repo, int) {
	if repo, _, ok := db.ResolveRepo(root); ok {
		return repo, 0
	}
	// Not enrolled — auto-enroll. Use git top-level as the canonical path so
	// worktrees of the same repo always enroll at the same location.
	enrollPath := root
	if topLevel, err := gitutil.TopLevel(root); err == nil {
		enrollPath = topLevel
	}
	uname, uErr := snapshot.UniqueName(db, snapshot.DeriveRepoName(enrollPath))
	if uErr != nil {
		return nil, printErr(uErr)
	}
	if _, err := db.EnrollRepo(uname, enrollPath, enrollPath, 0); err != nil {
		return nil, printErr(err)
	}
	repo, err := db.GetRepoByPath(enrollPath)
	if err != nil {
		return nil, printErr(err)
	}
	// Record the git-common-dir for O(1) cross-worktree lookup (schema V4).
	if repo != nil {
		if cd, cdErr := gitutil.CommonDir(enrollPath); cdErr == nil {
			_ = db.SetRepoCommonDir(repo.ID, cd)
		}
	}
	return repo, 0
}

// repoFileCap returns the enrolled repo's file cap for root, or 0 (unlimited) if
// not enrolled. 3-tier resolution finds the repo from any worktree/cwd so the
// cap matches the cap used when the baseline snapshot was stored.
func repoFileCap(db *snapshot.DB, root string) int {
	repo, _, ok := db.ResolveRepo(root)
	if !ok {
		return 0
	}
	return repo.FileCap
}

// lookupRepoID returns the repo_id for the enrolled repo containing root, or -1
// if none. Uses 3-tier resolution so linked worktrees of the same repo resolve
// to the same repo_id. Read commands treat -1 as "no history for this repo".
func lookupRepoID(db *snapshot.DB, root string) int64 {
	repo, _, ok := db.ResolveRepo(root)
	if !ok {
		return -1
	}
	return repo.ID
}

// withRepoRefreshLock runs fn while holding the E6 refresh lock for repoID — the
// same cross-process advisory lock the PostToolUse guard hook takes around its
// ir.json load-modify-save. Without it a CLI reindex/index and a concurrent hook
// interleave their ir.json writes and one silently loses (the guard then validates
// against a stale symbol set right after the user explicitly refreshed — #137).
// Fail-open: if the store dir can't be resolved, fn runs unlocked (the lock is
// best-effort and shares the store dir with the hook, so the paths always match).
func withRepoRefreshLock(repoID int64, fn func()) {
	dir, err := runechoDir()
	if err != nil {
		fn()
		return
	}
	store.WithFileLock(store.RefreshLockPath(dir, repoID), fn)
}

// removeRefreshLock unlinks the E6 refresh lock file for a repo that has just
// been purged. Best-effort and silent on any error, including "not there" —
// the lock is advisory scratch state, not data, and repos that never took the
// E6 path never created one.
//
// Stops the leak; does NOT clean up after it. Locks orphaned by a repo purged
// before this shipped are never swept — 116 lock files against 102 enrolments
// on the box that motivated #370's hygiene item, and this removes none of them.
// Saying it "bounds the count to live repos" would be a claim that is true on
// no existing store. A sweeper for the existing backlog is still owed.
func removeRefreshLock(repoID int64) {
	dir, err := runechoDir()
	if err != nil {
		return
	}
	_ = os.Remove(store.RefreshLockPath(dir, repoID))
}

// orphanRefreshLocks returns the paths of E6 refresh locks in the store dir
// whose repo id has no row in `repos`, newest-last by name so the caller can
// print a stable list.
//
// #384: removeRefreshLock stopped the leak at purge time but swept nothing that
// had already leaked — 116 lock files against 102 enrolments on the box that
// motivated it. This is the sweeper that was owed.
//
// A name RefreshLockID refuses is skipped, never guessed at: this list is what
// a --yes run deletes, so "did not parse" must mean "not ours".
func orphanRefreshLocks(live map[int64]struct{}) ([]string, error) {
	dir, err := runechoDir()
	if err != nil {
		return nil, err
	}
	matches, err := filepath.Glob(store.RefreshLockGlob(dir))
	if err != nil {
		return nil, err
	}
	var orphans []string
	for _, p := range matches {
		id, ok := store.RefreshLockID(filepath.Base(p))
		if !ok {
			continue
		}
		if _, ok := live[id]; !ok {
			orphans = append(orphans, p)
		}
	}
	sort.Strings(orphans)
	return orphans, nil
}

// liveRepoIDs projects an enrolment list onto the id set orphanRefreshLocks
// tests against.
func liveRepoIDs(repos []snapshot.Repo) map[int64]struct{} {
	live := make(map[int64]struct{}, len(repos))
	for i := range repos {
		live[repos[i].ID] = struct{}{}
	}
	return live
}

// sweepRefreshLocks removes the given lock files, returning how many went away.
// Best-effort and silent per file, exactly as removeRefreshLock is: a lock is
// advisory scratch state, and a sweep that aborts halfway because one file was
// unreadable would leave the store dir in a worse state than not sweeping.
func sweepRefreshLocks(paths []string) int {
	removed := 0
	for _, p := range paths {
		if err := os.Remove(p); err == nil {
			removed++
		}
	}
	return removed
}

// enrolledRepoID returns the repo_id of an already-enrolled repo at root, or -1.
// Unlike mustOpenDB it never creates the store dir, and unlike resolveRepoForWrite
// it never enrolls — the bare `runecho-ir [root]` index stays ungated. It exists
// only to let that path coordinate on the E6 refresh lock when the tree happens to
// be enrolled (so a bare index and the hook don't lose each other's ir.json). Any
// failure to resolve returns -1, which callers treat as "run unlocked".
func enrolledRepoID(root string) int64 {
	dir, err := runechoDir()
	if err != nil {
		return -1
	}
	dbPath := filepath.Join(dir, "history.db")
	if _, err := os.Stat(dbPath); err != nil {
		return -1 // no store here — nothing to coordinate with
	}
	db, err := snapshot.OpenFast(dbPath)
	if err != nil {
		return -1
	}
	defer db.Close()
	return lookupRepoID(db, root)
}

// printErr writes "Error: <err>" to stderr and returns ExitError.
// It replaces the old fatal() helper: instead of calling os.Exit directly,
// callers return the code so main() (and tests) control process exit.
func printErr(err error) int {
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	return ExitError
}
