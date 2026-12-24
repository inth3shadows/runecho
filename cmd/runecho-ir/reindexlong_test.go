package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inth3shadows/runecho/internal/indexbuild"
	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/store"
)

// slowRepo enrolls a repo with an index, then makes every reindex's first limit
// too short for it.
func slowRepo(t *testing.T) (home, root, name string) {
	t.Helper()
	if !store.CanLock {
		t.Skip("the longer build needs file locks")
	}
	home, root = t.TempDir(), t.TempDir()
	name = enrollForReindex(t, home, root)
	old := reindexLimit
	reindexLimit = time.Nanosecond
	t.Cleanup(func() { reindexLimit, indexbuild.OnPoint = old, nil })
	return home, root, name
}

func reindexCmd(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	return runWith(t, home, append([]string{"runecho-ir", "repo", "reindex"}, args...))
}

func addGoFunc(t *testing.T, root, name string) {
	t.Helper()
	src := fmt.Sprintf("package main\n\nfunc %s() {}\n", name)
	if err := os.WriteFile(filepath.Join(root, strings.ToLower(name)+".go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

// failLongBuilds makes files disappear during each round of the longer build.
func failLongBuilds(root string) {
	path := filepath.Join(root, "fleeting.go")
	indexbuild.OnPoint = func(point string) {
		switch point {
		case "round":
			_ = os.WriteFile(path, []byte("package main\n"), 0o644)
		case "first-pass":
			_ = os.Remove(path)
		}
	}
}

// A stale index that can be read is a common reason to be here: the longer build
// must not take it for a current one.
func TestReindex_StaleIndexStillBuilds(t *testing.T) {
	home, root, name := slowRepo(t)
	addGoFunc(t, root, "Fresh")
	db := openStore(t, home)
	repo := repoByName(t, db, name)
	before := reindexSnapshotCount(t, db, repo.ID)

	code, out, errOut := reindexCmd(t, home, name)
	if code != 0 || !strings.Contains(out, "finished by the longer build") {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	x, err := ir.Load(filepath.Join(root, ".ai", "ir.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := x.Files["fresh.go"]; !ok {
		t.Error("the new file is not in ir.json")
	}
	if n := reindexSnapshotCount(t, db, repo.ID); n != before+1 {
		t.Errorf("reindex snapshots = %d, want %d", n, before+1)
	}
}

func TestReindex_LongBuildReleasesLock(t *testing.T) {
	home, _, name := slowRepo(t)
	repo := repoByName(t, openStore(t, home), name)
	reached := false
	indexbuild.OnPoint = func(point string) {
		if point != "first-pass" {
			return
		}
		reached = true
		unlock, ok := store.TryFileLock(store.RefreshLockPath(home, repo.ID))
		if !ok {
			t.Error("an edit would wait for the slow part of the build")
			return
		}
		unlock()
	}
	if code, _, errOut := reindexCmd(t, home, name); code != 0 || !reached {
		t.Fatalf("exit %d, longer build ran: %v\n%s", code, reached, errOut)
	}
}

func TestReindex_LockHeldTypedFails(t *testing.T) {
	home, _, name := slowRepo(t)
	if code, _, errOut := reindexCmd(t, home, name); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	locks, err := filepath.Glob(filepath.Join(home, "index-builds", "*.lock"))
	if err != nil || len(locks) != 1 {
		t.Fatalf("lock files: %v (%v)", locks, err)
	}
	unlock, ok := store.TryFileLock(locks[0])
	if !ok {
		t.Fatal("the finished build still holds its lock")
	}
	defer unlock()
	for _, tc := range []struct {
		arg  string
		code int
	}{{name, ExitError}, {"--all", ExitOK}} {
		code, _, errOut := reindexCmd(t, home, tc.arg)
		if code != tc.code || strings.Count(errOut, "already running") != 1 {
			t.Errorf("%s: exit %d, want %d with one line saying so:\n%s", tc.arg, code, tc.code, errOut)
		}
	}
}

func TestReindex_FailingRootWaitsADay(t *testing.T) {
	home, root, name := slowRepo(t)
	failLongBuilds(root)
	for i := 1; i <= 2; i++ {
		code, _, errOut := reindexCmd(t, home, "--all")
		if code != ExitError || !strings.Contains(errOut, "files disappeared") {
			t.Fatalf("run %d: exit %d, want a failure that says why:\n%s", i, code, errOut)
		}
	}
	code, _, errOut := reindexCmd(t, home, "--all")
	if code != ExitOK || !strings.Contains(errOut, "1 repo(s) skipped") || !strings.Contains(errOut, name) {
		t.Errorf("third run: exit %d, want one line naming the skipped repo:\n%s", code, errOut)
	}
	t.Chdir(root) // the git hooks run `reindex .`
	if code, _, errOut := reindexCmd(t, home, "."); code != ExitOK || !strings.Contains(errOut, "1 repo(s) skipped") {
		t.Errorf("from a git hook: exit %d, want it skipped too:\n%s", code, errOut)
	}
	// Asked for by name, it always tries, and success ends the pause.
	if code, _, _ := reindexCmd(t, home, name); code != ExitError {
		t.Errorf("by name: exit %d, want the build to be tried and fail", code)
	}
	indexbuild.OnPoint = nil
	reindexLimit = ir.DefaultGenerateTimeout
	if code, _, errOut := reindexCmd(t, home, name); code != ExitOK {
		t.Fatalf("by name: exit %d: %s", code, errOut)
	}
	if code, out, errOut := reindexCmd(t, home, "--all"); code != ExitOK || !strings.Contains(out, name) || strings.Contains(errOut, "skipped") {
		t.Errorf("still paused after a good reindex (exit %d):\n%s%s", code, out, errOut)
	}
}

// pauseRepo makes the longer build fail until unattended reindexes skip root.
func pauseRepo(t *testing.T, home, root string) {
	t.Helper()
	failLongBuilds(root)
	reindexCmd(t, home, "--all")
	reindexCmd(t, home, "--all")
	if _, _, errOut := reindexCmd(t, home, "--all"); !strings.Contains(errOut, "1 repo(s) skipped") {
		t.Fatalf("not paused:\n%s", errOut)
	}
	indexbuild.OnPoint = nil
}

// A longer limit is how someone would fix a repo that keeps failing.
func TestReindex_SetLimitEndsTheSkipping(t *testing.T) {
	for _, arg := range []string{"--all", "."} {
		t.Run(arg, func(t *testing.T) {
			home, root, name := slowRepo(t)
			pauseRepo(t, home, root)
			t.Chdir(root)
			t.Setenv(ir.TimeoutEnv, "10m")
			code, out, errOut := reindexCmd(t, home, arg)
			if code != ExitOK || !strings.Contains(out, name) || strings.Contains(errOut, "skipped") {
				t.Errorf("exit %d, want it reindexed:\n%s%s", code, out, errOut)
			}
		})
	}
}

// An edit holds the build lock for an instant each time it checks for a build.
func TestReindex_SuccessEndsPauseWhileBuildLockIsHeld(t *testing.T) {
	home, root, name := slowRepo(t)
	pauseRepo(t, home, root)
	locks, _ := filepath.Glob(filepath.Join(home, "index-builds", "*.lock"))
	if len(locks) != 1 {
		t.Fatalf("lock files: %v", locks)
	}
	unlock, ok := store.TryFileLock(locks[0])
	if !ok {
		t.Fatal("lock is held")
	}
	reindexLimit = ir.DefaultGenerateTimeout
	code, _, errOut := reindexCmd(t, home, name)
	unlock()
	if code != ExitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if _, _, errOut := reindexCmd(t, home, "--all"); strings.Contains(errOut, "skipped") {
		t.Errorf("still paused after a good reindex:\n%s", errOut)
	}
}

// Killed partway, the hourly job and the git hooks count as failed; Ctrl-C on a
// typed reindex does not.
func TestReindex_OnlyUnattendedCountsBeforeItEnds(t *testing.T) {
	for arg, want := range map[string]int{"--all": 1, ".": 1, "dedup-fixture": 0} {
		t.Run(arg, func(t *testing.T) {
			home, root, _ := slowRepo(t)
			t.Chdir(root)
			got := -1
			indexbuild.OnPoint = func(point string) {
				if point == "round" {
					m, _ := filepath.Glob(filepath.Join(home, "index-builds", "*.pause.json"))
					got = len(m)
				}
			}
			reindexCmd(t, home, arg)
			if got != want {
				t.Errorf("failures recorded during the build: %d, want %d", got, want)
			}
		})
	}
}

// Adding a repo again is how its cap is changed: the old failures say nothing.
func TestRepoAdd_ClearsPause(t *testing.T) {
	home, root, name := slowRepo(t)
	pauseRepo(t, home, root)
	if code, _, errOut := runWith(t, home, []string{"runecho-ir", "repo", "rm", name}); code != ExitOK {
		t.Fatalf("repo rm: exit %d: %s", code, errOut)
	}
	runWith(t, home, []string{"runecho-ir", "repo", "add", "--name=" + name, "--cap=1", "--no-hooks", root})
	if _, _, errOut := reindexCmd(t, home, "--all"); strings.Contains(errOut, "skipped") {
		t.Errorf("still paused after repo add:\n%s", errOut)
	}
}

// Someone is waiting for `repo add`, and a limit set by hand is meant.
func TestReindex_ShortLimitStillFails(t *testing.T) {
	home, _, name := slowRepo(t)
	second := t.TempDir()
	irGitInit(t, second)
	if code, _, errOut := runWith(t, home, []string{"runecho-ir", "repo", "add", "--name=second", "--no-hooks", second}); code != ExitError || !strings.Contains(errOut, "deadline exceeded") {
		t.Errorf("repo add: exit %d:\n%s", code, errOut)
	}
	t.Setenv(ir.TimeoutEnv, "1ns")
	if code, _, errOut := reindexCmd(t, home, name); code != ExitError || !strings.Contains(errOut, "deadline exceeded") {
		t.Errorf("with %s: exit %d:\n%s", ir.TimeoutEnv, code, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "index-builds")); err == nil {
		t.Error("a longer build was started")
	}
}

// A root whose longer builds never succeeded has no state file, only a pause and
// the build lock.
func TestReindexAll_PruneDropsLockOfFailedRoot(t *testing.T) {
	home, root, name := slowRepo(t)
	failLongBuilds(root)
	reindexCmd(t, home, name)
	indexbuild.OnPoint = nil
	files := func() []string {
		m, _ := filepath.Glob(filepath.Join(home, "index-builds", "*"))
		return m
	}
	if got := files(); len(got) != 2 {
		t.Fatalf("want a pause and a lock, have %v", got)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	reindexCmd(t, home, "--all", "--prune")
	if got := files(); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
}

func TestReindexAll_PruneDropsStateOfRemovedRoots(t *testing.T) {
	home, root, _ := slowRepo(t)
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	addGoFunc(t, gone, "Gone")
	enrollAt(t, home, "gone", gone)
	states := func() int {
		m, _ := filepath.Glob(filepath.Join(home, "index-builds", "*"))
		return len(m)
	}
	if code, _, errOut := reindexCmd(t, home, "--all"); code != ExitOK || states() != 4 {
		t.Fatalf("exit %d, %d files, want a state and a lock for each root:\n%s", code, states(), errOut)
	}
	failLongBuilds(gone)
	reindexCmd(t, home, "gone")
	indexbuild.OnPoint = nil
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	reindexCmd(t, home, "--all")
	if n := states(); n != 5 {
		t.Errorf("%d files after a plain --all, want 5: the failure is recorded too", n)
	}
	reindexCmd(t, home, "--all", "--prune")
	if n := states(); n != 2 {
		t.Errorf("%d files after --prune, want 2 for %s", n, root)
	}
}
