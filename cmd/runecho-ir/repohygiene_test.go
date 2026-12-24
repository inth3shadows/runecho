package main

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGitignoreCoversCmdBuildOutputs pins that `go build .` inside any
// cmd/<name>/ produces a binary .gitignore already covers, so `git add -A`
// cannot commit it (a 40MB runecho-ir nearly shipped on the #375 branch). It
// enumerates cmd/ rather than listing names, so a new command fails here until
// its binary is ignored too.
func TestGitignoreCoversCmdBuildOutputs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", root, "rev-parse", "--is-inside-work-tree").Run(); err != nil {
		t.Skip("not inside a git work tree")
	}
	entries, err := os.ReadDir(filepath.Join(root, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		if !e.IsDir() || !hasMainPackage(t, filepath.Join(root, "cmd", e.Name())) {
			continue
		}
		checked++
		bin := filepath.ToSlash(filepath.Join("cmd", e.Name(), e.Name()))
		// core.excludesFile=/dev/null: only the repo's own rules count — a
		// developer's global ignore covering the name would otherwise pass here
		// and still let `git add -A` commit the binary on another machine.
		// ($GIT_DIR/info/exclude is also local-only, but worktrees share it and
		// nothing in this repo writes to it.)
		if err := exec.Command("git", "-c", "core.excludesFile=/dev/null", "-C", root, "check-ignore", "-q", "--no-index", bin).Run(); err != nil {
			t.Errorf("%s (the output of `go build .` in cmd/%s) is not ignored by .gitignore", bin, e.Name())
		}
	}
	if checked == 0 {
		t.Fatal("found no package-main directories under cmd/; the test is checking nothing")
	}
}

func hasMainPackage(t *testing.T, dir string) bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.PackageClauseOnly)
		if err != nil {
			t.Fatal(err)
		}
		if file.Name.Name == "main" {
			return true
		}
	}
	return false
}

// runInstallSh runs the real install.sh in a tree whose three commands are the
// given sources ("" for an empty main), under a folder with an empty .git. It
// returns the folder the binaries went to.
func runInstallSh(t *testing.T, sources map[string]string) (bin, out string, err error) {
	t.Helper()
	tree, bin := installTree(t, sources)
	out, err = installFrom(tree, bin)
	return bin, out, err
}

func installFrom(tree, bin string, env ...string) (string, error) {
	cmd := exec.Command("bash", filepath.Join(tree, "install.sh"))
	cmd.Dir = tree
	cmd.Env = append(os.Environ(), "RUNECHO_BIN_DIR="+bin, "RUNECHO_VERSION=v0.0.1", "GOFLAGS=")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func installTree(t *testing.T, sources map[string]string) (tree, bin string) {
	t.Helper()
	for _, tool := range []string{"bash", "go", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not available")
		}
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	tree, bin = filepath.Join(base, "build"), filepath.Join(base, "bin")
	files := map[string]string{"install.sh": string(script), "go.mod": "module github.com/inth3shadows/runecho\n\ngo 1.26\n"}
	for _, name := range []string{"runecho-ir", "runecho-mcp", "runecho-guard"} {
		files["cmd/"+name+"/main.go"] = "package main\n\nfunc main() {}\n" + sources[name]
	}
	for name, content := range files {
		path := filepath.Join(tree, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(base, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return tree, bin
}

// freshen builds in a temp dir, and an empty .git folder above it made every
// build fail with "error obtaining VCS status".
func TestInstallIgnoresStrayGitDir(t *testing.T) {
	bin, out, err := runInstallSh(t, nil)
	if err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	if got, want := dirNames(t, bin), "runecho-guard runecho-ir runecho-mcp"; got != want {
		t.Errorf("installed %q, want %q", got, want)
	}
	if _, err := exec.LookPath(filepath.Join(bin, "runecho-ir")); err != nil {
		t.Errorf("not executable: %v", err)
	}
}

// The three share one store, so a failed build must not leave new ones next to
// old ones. freshen compares only runecho-ir's version, and would not retry.
func TestInstallFailureReplacesNothing(t *testing.T) {
	for _, broken := range []string{"runecho-ir", "runecho-mcp", "runecho-guard"} {
		bin, out, err := runInstallSh(t, map[string]string{broken: "var x int = nope\n"})
		if err == nil || !strings.Contains(out, "undefined: nope") {
			t.Fatalf("want a compile error in %s, got err=%v:\n%s", broken, err, out)
		}
		if got := dirNames(t, bin); got != "" {
			t.Errorf("%s failed to build, but the bin folder has %q", broken, got)
		}
	}
}

// freshen retries until runecho-ir is new, so it must be moved last.
func TestInstallMovesRunechoIRLast(t *testing.T) {
	tree, bin := installTree(t, nil)
	tools := t.TempDir()
	fake := "#!/bin/sh\nfor last; do :; done\ncase $last in */runecho-guard) exit 1;; esac\nPATH=${PATH#*:} exec mv \"$@\"\n"
	if err := os.WriteFile(filepath.Join(tools, "mv"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := installFrom(tree, bin, "PATH="+tools+":"+os.Getenv("PATH")); err == nil {
		t.Fatalf("install.sh passed although a move failed:\n%s", out)
	}
	if got := dirNames(t, bin); got != "runecho-mcp" {
		t.Errorf("bin folder has %q, want only runecho-mcp", got)
	}
}

// A hand-run install can overlap the hourly one.
func TestInstallTwiceAtOnce(t *testing.T) {
	tree, bin := installTree(t, nil)
	type result struct {
		out string
		err error
	}
	results := make(chan result)
	const runs = 3
	for i := 0; i < runs; i++ {
		go func() {
			time.Sleep(time.Duration(i) * 150 * time.Millisecond)
			out, err := installFrom(tree, bin)
			results <- result{out, err}
		}()
	}
	for i := 0; i < runs; i++ {
		if r := <-results; r.err != nil {
			t.Errorf("an overlapping install failed: %v\n%s", r.err, r.out)
		}
	}
	if got, want := dirNames(t, bin), "runecho-guard runecho-ir runecho-mcp"; got != want {
		t.Errorf("installed %q, want %q", got, want)
	}
}

// Windows refuses to replace a running .exe but lets it be renamed.
func TestInstallMovesOldExeAside(t *testing.T) {
	tree, bin := installTree(t, nil)
	for i := 0; i < 3; i++ {
		if out, err := installFrom(tree, bin, `WINDIR=C:\Windows`); err != nil {
			t.Fatalf("install %d: %v\n%s", i, err, out)
		}
	}
	want := "runecho-guard.exe runecho-guard.exe~ runecho-ir.exe runecho-ir.exe~ runecho-mcp.exe runecho-mcp.exe~"
	if got := dirNames(t, bin); got != want {
		t.Errorf("installed %q, want %q", got, want)
	}
}

// A killed install leaves its temporary folder; a later one removes it, but not
// that of an install still running.
func TestInstallRemovesOldLeftovers(t *testing.T) {
	tree, bin := installTree(t, nil)
	old, recent := filepath.Join(bin, ".runecho-new.old111"), filepath.Join(bin, ".runecho-new.recent")
	for _, dir := range []string{old, recent} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "runecho-ir"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	then := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, then, then); err != nil {
		t.Fatal(err)
	}
	if out, err := installFrom(tree, bin); err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	if got, want := dirNames(t, bin), ".runecho-new.recent runecho-guard runecho-ir runecho-mcp"; got != want {
		t.Errorf("bin folder has %q, want %q", got, want)
	}
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}
