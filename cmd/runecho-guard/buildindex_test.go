package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inth3shadows/runecho/internal/indexbuild"
	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
	"github.com/inth3shadows/runecho/internal/store"
	"github.com/inth3shadows/runecho/internal/version"
)

func hasIndex(root string) bool {
	_, err := os.Stat(filepath.Join(root, ".ai", "ir.json"))
	return err == nil
}

// replaceStartBuild records build requests instead of building.
func replaceStartBuild(t *testing.T) *[]string {
	t.Helper()
	var calls []string
	old := startBuild
	startBuild = func(root, repo string) error { calls = append(calls, repo+" "+root); return nil }
	t.Cleanup(func() { startBuild = old })
	return &calls
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// TestHookNeverBuildsInline: a full build inside the hook is cut off at 4s on a
// large repo, saves nothing, and starts again at the next edit (#580).
func TestHookNeverBuildsInline(t *testing.T) {
	_, wt2 := twoWorktrees(t)
	calls := replaceStartBuild(t)
	file := filepath.Join(wt2, "a.go")
	if got := refreshIRForFile(file); got != "build-start" {
		t.Errorf("outcome = %q, want build-start", got)
	}
	if hasIndex(wt2) {
		t.Error("the hook built the index itself")
	}
	if len(*calls) != 1 || (*calls)[0] != "r "+wt2 {
		t.Errorf("build requests = %q, want one for wt2", *calls)
	}
}

func TestVerdictOwnNameAfterBuild(t *testing.T) {
	_, wt2 := twoWorktrees(t)
	b := filepath.Join(wt2, "b.go")
	e6Write(t, b, "package x\n\nfunc OnlyHere() {}\n")
	if !asksAbout(t, wt2, "OnlyHere") {
		t.Fatal("precondition: OnlyHere should be unknown before the build")
	}
	refreshIRForFile(b)
	if asksAbout(t, wt2, "OnlyHere") {
		t.Error("a function this worktree defines is still unknown after its first build")
	}
}

// TestVerdictMergedNameAfterEdit: a per-file refresh cannot see what a merge
// brought into other files, so the edit after one also starts a build.
func TestVerdictMergedNameAfterEdit(t *testing.T) {
	wt1, wt2 := twoWorktrees(t)
	a2 := filepath.Join(wt2, "a.go")
	refreshIRForFile(a2)

	e6Write(t, filepath.Join(wt1, "m.go"), "package x\n\nfunc Merged() {}\n")
	gitRun(t, wt1, "add", "m.go")
	gitRun(t, wt1, "commit", "-qm", "m")
	head, err := exec.Command("git", "-C", wt1, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	gitRun(t, wt2, "merge", "-q", "--ff-only", strings.TrimSpace(string(head)))
	if !asksAbout(t, wt2, "Merged") {
		t.Fatal("precondition: Merged should be unknown right after the merge")
	}
	if got := refreshIRForFile(filepath.Join(wt2, "README.md")); got != "unchanged" {
		t.Errorf("outcome = %q, want unchanged", got)
	}
	if asksAbout(t, wt2, "Merged") {
		t.Error("a function a merge brought in is still unknown after the next edit")
	}

	calls := replaceStartBuild(t)
	refreshIRForFile(a2)
	if len(*calls) != 0 {
		t.Errorf("an edit with no new commit asked for a build: %q", *calls)
	}
}

// TestHookEnrolledSubfolderUnchanged: the hook's root is the whole repository, so
// a subfolder's enrollment must not get a build that is allowed to finish.
func TestHookEnrolledSubfolderUnchanged(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitInit(t, repo)
	sub := filepath.Join(repo, "pkg")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "a.go")
	e6Write(t, file, "package x\n\nfunc A() {}\n")
	home := t.TempDir()
	t.Setenv("RUNECHO_HOME", home)
	enrollForRefresh(t, home, sub)
	calls := replaceStartBuild(t)
	for _, want := range []string{"bootstrapped", "unchanged"} {
		if got := refreshIRForFile(file); got != want {
			t.Errorf("outcome = %q, want %q", got, want)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("a subfolder enrollment asked for a background build: %q", *calls)
	}
}

// TestBuildInterleavings: wherever an edit lands relative to a build, its name
// must be in ir.json and in the store once both are done.
func TestBuildInterleavings(t *testing.T) {
	for _, tc := range []struct {
		point  string // the build is stopped here while the edit is made
		hook   bool   // false: the hook for this edit was cut off
		waits  bool   // the hook has to wait for the build's lock
		result string
	}{
		{"first-pass", true, false, "build-running"},
		{"first-pass", false, false, ""},
		{"locked", true, true, "unchanged"},
		{"locked", false, false, ""},
		{"hashed", true, true, "refreshed"},
		{"saved", true, true, "refreshed"},
		{"stored", true, true, "refreshed"},
	} {
		t.Run(fmt.Sprintf("%s hook=%v", tc.point, tc.hook), func(t *testing.T) {
			_, wt2 := twoWorktrees(t)
			b := filepath.Join(wt2, "b.go")
			outcome := make(chan string, 1)
			waiting := make(chan struct{}, 8)
			refreshStepHook = func(step string) {
				if step == "lock-wait" {
					waiting <- struct{}{}
				}
			}
			indexbuild.OnPoint = func(point string) {
				if point != tc.point {
					return
				}
				e6Write(t, b, "package x\n\nfunc Late() {}\n")
				switch {
				case tc.waits:
					go func() { outcome <- refreshIRForFile(b) }()
					<-waiting
				case tc.hook:
					outcome <- refreshIRForFile(b)
				}
			}
			t.Cleanup(func() { indexbuild.OnPoint, refreshStepHook = nil, nil })

			runBuildIndex(wt2, "r")
			if tc.hook {
				if got := <-outcome; got != tc.result {
					t.Errorf("hook outcome = %q, want %q", got, tc.result)
				}
			}
			x, err := ir.Load(filepath.Join(wt2, ".ai", "ir.json"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := x.Files["b.go"]; !ok {
				t.Error("the edit is missing from ir.json")
			}
			if asksAbout(t, wt2, "Late") {
				t.Error("the edit is missing from the store")
			}
		})
	}
}

// TestBuildAlwaysWritesStore: ir.json being current does not mean the store is.
func TestBuildAlwaysWritesStore(t *testing.T) {
	setup := func(t *testing.T) (wt1, wt2 string) {
		wt1, wt2 = twoWorktrees(t)
		b := filepath.Join(wt2, "b.go")
		e6Write(t, b, "package x\n\nfunc Mine() {}\n")
		refreshIRForFile(b)
		if asksAbout(t, wt2, "Mine") {
			t.Fatal("precondition: Mine should be known after its own edit")
		}
		return wt1, wt2
	}
	commitThenEdit := func(t *testing.T, wt2 string) {
		t.Helper()
		gitRun(t, wt2, "add", ".")
		gitRun(t, wt2, "commit", "-qm", "mine")
		refreshIRForFile(filepath.Join(wt2, "README.md"))
	}

	// The post-commit hook reindexes the enrolled root, not the worktree that
	// committed, and that snapshot is then the newest.
	t.Run("after a reindex of the enrolled root", func(t *testing.T) {
		wt1, wt2 := setup(t)
		db, err := snapshot.Open(filepath.Join(os.Getenv("RUNECHO_HOME"), "history.db"))
		if err != nil {
			t.Fatal(err)
		}
		x, err := ir.Load(filepath.Join(wt1, ".ai", "ir.json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.SaveReindexSnapshot(1, "", wt1, x); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if !asksAbout(t, wt2, "Mine") {
			t.Fatal("precondition: the reindex should hide Mine")
		}
		commitThenEdit(t, wt2)
		if asksAbout(t, wt2, "Mine") {
			t.Error("a worktree's own function is still unknown after a commit and a build")
		}
	})

	t.Run("after a hook cut off before the store write", func(t *testing.T) {
		_, wt2 := setup(t)
		c := filepath.Join(wt2, "c.go")
		e6Write(t, c, "package x\n\nfunc Lost() {}\n")
		func() {
			defer func() { _ = recover() }()
			refreshStepHook = func(step string) {
				if step == "roll" {
					panic("cut off")
				}
			}
			defer func() { refreshStepHook = nil }()
			refreshIRForFile(c)
		}()
		if !asksAbout(t, wt2, "Lost") {
			t.Fatal("precondition: Lost should not have reached the store")
		}
		commitThenEdit(t, wt2)
		if asksAbout(t, wt2, "Lost") {
			t.Error("an edit that never reached the store is still unknown after a build")
		}
	})
}

// TestBackgroundBuilds: only a clear answer that the root is not a subfolder
// allows a build that may finish.
func TestBackgroundBuilds(t *testing.T) {
	base := t.TempDir()
	repo, plain := filepath.Join(base, "repo"), filepath.Join(base, "plain")
	bare := filepath.Join(plain, "bare")
	sub := filepath.Join(repo, "pkg")
	for _, dir := range []string{sub, plain, bare} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, repo, "init", "-q")
	gitRun(t, bare, "init", "-q", "--bare")
	check := func(root string, want bool) {
		t.Helper()
		if got := backgroundBuilds(&snapshot.Repo{Path: root}); got != want {
			t.Errorf("%s: %v, want %v", strings.TrimPrefix(root, base), got, want)
		}
	}
	check(repo, true)
	check(plain, true)
	check(bare, true)
	check(sub, false)
	check(filepath.Join(repo, "removed"), false)
	// A subfolder whose whole worktree was removed: nothing left to ask git about.
	check(filepath.Join(plain, "removed-worktree", "pkg"), false)
	file := filepath.Join(plain, "file")
	e6Write(t, file, "x")
	check(file, false)
	check(filepath.Join(plain, "removed-worktree"), true)
	check(filepath.Join(bare, "removed-worktree"), true)
	if backgroundBuilds(&snapshot.Repo{Path: repo, FileCap: 10}) {
		t.Error("a capped enrollment may be built past its cap")
	}

	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec sleep 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	check(sub, false) // git is too slow to say
}

// TestDetachedBuildOutlivesHook runs the hook as a real process: it must return
// cleanly and the build it started must finish on its own.
func TestDetachedBuildOutlivesHook(t *testing.T) {
	if !store.CanLock {
		t.Skip("no background builds on this platform")
	}
	_, wt2 := twoWorktrees(t)
	home := os.Getenv("RUNECHO_HOME")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "--outcome-mode")
	cmd.Env = append(os.Environ(), asGuardEnv+"=1")
	cmd.Stdin = strings.NewReader(fmt.Sprintf(
		`{"session_id":"s","tool_name":"Write","tool_input":{"file_path":%q,"content":"x"}}`, filepath.Join(wt2, "a.go")))
	// A pipe, not a file: a build that inherited it would hold up Run.
	cmd.Stdout = struct{ io.Writer }{io.Discard}
	if err := cmd.Run(); err != nil {
		t.Fatalf("hook: %v", err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		// Current: finished, recorded, and the build lock is free again.
		if hasIndex(wt2) && indexbuild.Check(home, wt2, version.Version, "", true) == indexbuild.Current {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background build never finished")
		}
	}
}
