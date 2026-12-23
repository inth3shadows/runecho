package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/inth3shadows/runecho/internal/gitutil"
	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
)

// repairRepo enrolls a committed repo holding Existing, indexes it, and adds a
// linked worktree. Both roots are symlink-free.
func repairRepo(t *testing.T) (wt1, wt2 string) {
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

// TestResaveRepairsMissedRoll: a refresh cut off between saving ir.json and
// writing the store left the store behind for good, because re-saving the file
// found ir.json up to date and stopped there (#580).
func TestResaveRepairsMissedRoll(t *testing.T) {
	wt1, _ := repairRepo(t)
	file, irPath := filepath.Join(wt1, "a.go"), filepath.Join(wt1, ".ai", "ir.json")
	e6Write(t, file, "package x\n\nfunc Existing() {}\n\nfunc Added() {}\n")

	// The cut-off refresh: ir.json saved, store not written.
	existing, err := ir.Load(irPath)
	if err != nil {
		t.Fatal(err)
	}
	updated, changed, err := ir.NewGenerator(ir.GeneratorConfig{}).UpdateFile(existing, wt1, file)
	if err != nil || !changed {
		t.Fatalf("UpdateFile = changed %v, %v", changed, err)
	}
	if err := updated.Save(irPath); err != nil {
		t.Fatal(err)
	}
	if !asksAbout(t, wt1, "Added") {
		t.Fatal("precondition: the store should not know Added yet")
	}

	if got := refreshIRForFile(file); got != "repaired" {
		t.Errorf("re-save outcome = %q, want repaired", got)
	}
	if asksAbout(t, wt1, "Added") {
		t.Error("Added is still flagged after the file was re-saved")
	}
	if got := refreshIRForFile(file); got != "unchanged" {
		t.Errorf("second re-save outcome = %q, want unchanged", got)
	}
}

// TestDocsEditLeavesSiblingRowAlone: every worktree shares one store row, so an
// edit to a file that isn't indexed must not make its worktree's row the newest.
func TestDocsEditLeavesSiblingRowAlone(t *testing.T) {
	wt1, wt2 := repairRepo(t)
	b := filepath.Join(wt2, "b.go")
	e6Write(t, b, "package x\n\nfunc OnlyInSecond() {}\n")
	refreshIRForFile(b)
	if asksAbout(t, wt2, "OnlyInSecond") {
		t.Fatal("precondition: OnlyInSecond should be known after its own edit")
	}

	readme := filepath.Join(wt1, "README.md")
	e6Write(t, readme, "more docs\n")
	if got := refreshIRForFile(readme); got != "unchanged" {
		t.Errorf("docs edit outcome = %q, want unchanged", got)
	}
	if asksAbout(t, wt2, "OnlyInSecond") {
		t.Error("a docs edit in one worktree made a sibling's own function unknown")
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
