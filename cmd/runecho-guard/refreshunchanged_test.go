package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/inth3shadows/runecho/internal/gitutil"
	"github.com/inth3shadows/runecho/internal/snapshot"
)

// twoWorktrees enrolls a committed repo holding Existing, indexes it, and adds a
// linked worktree. Both roots are symlink-free.
func twoWorktrees(t *testing.T) (wt1, wt2 string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt1, wt2 = filepath.Join(base, "wt1"), filepath.Join(base, "wt2")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q", wt1)
	e6Write(t, filepath.Join(wt1, "a.go"), "package x\n\nfunc Existing() {}\n")
	e6Write(t, filepath.Join(wt1, "README.md"), "docs\n")
	git("-C", wt1, "add", ".")
	git("-C", wt1, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "init")
	git("-C", wt1, "worktree", "add", "-q", "--detach", wt2)

	home := t.TempDir()
	t.Setenv("RUNECHO_HOME", home)
	t.Setenv("RUNECHO_DEBUG", "")
	enrollForRefresh(t, home, wt1)
	if got := refreshIRForFile(filepath.Join(wt1, "a.go")); got != "bootstrapped" {
		t.Fatalf("setup refresh = %q, want bootstrapped", got)
	}
	return wt1, wt2
}

// asksAbout reports whether writing a new file that calls name raises an ask.
func asksAbout(t *testing.T, dir, name string) bool {
	t.Helper()
	_, _, d := runHook(t, fmt.Sprintf(
		`{"session_id":"s","tool_name":"Write","tool_input":{"file_path":%q,"content":"package x\n\nfunc use() {\n\t%s()\n}\n"}}`,
		filepath.Join(dir, "use.go"), name))
	return d.Hook.PermissionDec == "ask"
}

// TestUnchangedEditLeavesStoreAlone: every worktree shares one auto snapshot, so
// an edit that changes nothing in the index, in a worktree whose index is older,
// must not replace it. Rolling there would "repair" a cut-off refresh, but also
// drops names the newer snapshot knows (#580, review of #585).
func TestUnchangedEditLeavesStoreAlone(t *testing.T) {
	wt1, wt2 := twoWorktrees(t)
	b := filepath.Join(wt2, "b.go")
	e6Write(t, b, "package x\n\nfunc OnlyInSecond() {}\n")
	refreshIRForFile(b)
	if asksAbout(t, wt2, "OnlyInSecond") {
		t.Fatal("precondition: OnlyInSecond should be known after its own edit")
	}

	e6Write(t, filepath.Join(wt1, "README.md"), "more docs\n")
	for _, name := range []string{"README.md", "a.go"} {
		if got := refreshIRForFile(filepath.Join(wt1, name)); got != "unchanged" {
			t.Errorf("%s: outcome = %q, want unchanged", name, got)
		}
		if asksAbout(t, wt2, "OnlyInSecond") {
			t.Errorf("%s: an edit that changed nothing made a sibling's function unknown", name)
		}
	}
}

func enrollForRefresh(t *testing.T, home, repo string) {
	t.Helper()
	db, err := snapshot.Open(filepath.Join(home, "history.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	id, err := db.EnrollRepo("r", repo, repo, 0)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if cd, err := gitutil.CommonDir(repo); err == nil {
		_ = db.SetRepoCommonDir(id, cd)
	}
}
