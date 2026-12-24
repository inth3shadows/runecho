//go:build unix

package indexbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
	"github.com/inth3shadows/runecho/internal/store"
)

type fixture struct {
	t    *testing.T
	home string
	main string // the enrolled repo
	root string // a linked worktree of it, holding a.go and b.go
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, home: filepath.Join(base, "home"), main: filepath.Join(base, "main"), root: filepath.Join(base, "wt")}
	if err := os.Mkdir(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	f.git(base, "init", "-q", f.main)
	f.write(filepath.Join(f.main, "a.go"), "package x\n\nfunc A() {}\n")
	f.write(filepath.Join(f.main, "b.go"), "package x\n\nfunc B() {}\n")
	f.git(f.main, "add", ".")
	f.git(f.main, "commit", "-qm", "init")
	f.addWorktree()
	f.enroll("r", f.main)
	t.Cleanup(func() { OnPoint = nil })
	return f
}

func (f *fixture) git(dir string, args ...string) {
	f.t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (f *fixture) addWorktree() {
	f.t.Helper()
	f.git(f.main, "worktree", "add", "-q", "--detach", f.root)
}

func (f *fixture) removeWorktree() {
	f.t.Helper()
	f.git(f.main, "worktree", "remove", "--force", f.root)
}

func (f *fixture) enroll(name, root string) {
	f.t.Helper()
	db, err := snapshot.Open(filepath.Join(f.home, "history.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.EnrollRepo(name, root, root, 0); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) write(path, content string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run() Result {
	return Run(Options{StoreDir: f.home, Repo: "r", Root: f.root, Release: "v1"})
}

func (f *fixture) want(got, want Result) {
	f.t.Helper()
	if got != want {
		f.t.Fatalf("result = %q, want %q (state: %+v)", got, want, f.state())
	}
}

func (f *fixture) state() state {
	f.t.Helper()
	id, _, err := identify(f.root)
	if err != nil {
		return state{}
	}
	return readState(f.home, f.root, id, "v1")
}

func (f *fixture) check(usable bool) Decision { return Check(f.home, f.root, "v1", "", usable) }

func (f *fixture) indexed(path string) bool {
	x, err := ir.Load(irPath(f.root))
	if err != nil {
		return false
	}
	_, ok := x.Files[path]
	return ok
}

// age makes the last recorded result d older.
func (f *fixture) age(d time.Duration) {
	f.t.Helper()
	s := f.state()
	s.At = s.At.Add(-d)
	if err := s.write(f.home); err != nil {
		f.t.Fatal(err)
	}
}

// onPoint runs fn the first n times the build reaches point.
func onPoint(point string, n int, fn func()) {
	OnPoint = func(p string) {
		if p == point && n > 0 {
			n--
			fn()
		}
	}
}

func TestBuildThenCurrent(t *testing.T) {
	f := newFixture(t)
	if got := f.check(false); got != Start {
		t.Errorf("before: %q, want start", got)
	}
	f.want(f.run(), Built)
	if !f.indexed("a.go") {
		t.Error("a.go is not indexed")
	}
	if got := f.check(true); got != Current {
		t.Errorf("after: %q, want current", got)
	}
	f.want(f.run(), NotDue)

	if got := Check(f.home, f.root, "v1", "another-commit", true); got != Start {
		t.Errorf("another HEAD: %q, want start", got)
	}
	if got := Check(f.home, f.root, "v2", "", true); got != Start {
		t.Errorf("another release: %q, want start", got)
	}
	if err := os.Remove(irPath(f.root)); err != nil {
		t.Fatal(err)
	}
	if got := f.check(false); got != Start {
		t.Errorf("index deleted: %q, want start", got)
	}
	f.want(f.run(), Built)
}

func TestBuildRunsOnce(t *testing.T) {
	f := newFixture(t)
	onPoint("first-pass", 1, func() {
		if got := f.check(false); got != Running {
			t.Errorf("during a build: %q, want running", got)
		}
		if got := f.run(); got != NotDue {
			t.Errorf("a second build: %q, want not-due", got)
		}
	})
	f.want(f.run(), Built)
}

// TestBuildCrashCoolsDown: a build that dies must free its lock, and must not be
// restarted by every edit that follows.
func TestBuildCrashCoolsDown(t *testing.T) {
	f := newFixture(t)
	crash := func() {
		defer func() { _ = recover() }()
		onPoint("first-pass", 1, func() { panic("crash") })
		f.run()
	}
	crash()
	if got := f.check(false); got != Cooldown {
		t.Fatalf("after a crash: %q, want cooldown", got)
	}
	f.want(f.run(), NotDue)
	f.age(firstCooldown)
	if got := f.check(false); got != Start {
		t.Fatalf("after 10 minutes: %q, want start", got)
	}
	crash()
	f.age(firstCooldown)
	if got := f.check(false); got != Cooldown {
		t.Errorf("10 minutes after a second crash: %q, want cooldown", got)
	}
	f.age(laterCooldown)
	f.want(f.run(), Built)
	if s := f.state(); s.Failures != 0 {
		t.Errorf("failures after a success = %d, want 0", s.Failures)
	}
}

func TestBuildVanishedFileRetriesThenCoolsDown(t *testing.T) {
	t.Run("once", func(t *testing.T) {
		f := newFixture(t)
		onPoint("first-pass", 1, func() { os.Remove(filepath.Join(f.root, "b.go")) })
		f.want(f.run(), Built)
		if f.indexed("b.go") || !f.indexed("a.go") {
			t.Error("want a.go indexed and b.go not")
		}
	})
	t.Run("every round", func(t *testing.T) {
		f := newFixture(t)
		round, generated := 0, ""
		OnPoint = func(p string) {
			switch p {
			case "round":
				round++
				generated = filepath.Join(f.root, fmt.Sprintf("gen%d.go", round))
				f.write(generated, "package x\n")
			case "first-pass":
				os.Remove(generated)
			}
		}
		f.want(f.run(), Failed)
		if round != maxRounds {
			t.Errorf("rounds = %d, want %d", round, maxRounds)
		}
		if _, err := os.Stat(irPath(f.root)); err == nil {
			t.Error("an index was saved while files kept disappearing")
		}
		if got := f.check(false); got != Cooldown {
			t.Errorf("after giving up: %q, want cooldown", got)
		}
	})
}

// TestBuildRootRemoved: a worktree removed during its build must not come back,
// or `git worktree add` refuses the path.
func TestBuildRootRemoved(t *testing.T) {
	for _, point := range []string{"round", "first-pass", "locked", "hashed"} {
		t.Run(point, func(t *testing.T) {
			f := newFixture(t)
			onPoint(point, 1, f.removeWorktree)
			f.want(f.run(), RootGone)
			if _, err := os.Lstat(f.root); !os.IsNotExist(err) {
				t.Errorf("the removed worktree is back: %v", err)
			}
			if _, err := os.Stat(statePath(f.home, f.root)); !os.IsNotExist(err) {
				t.Errorf("its state file was kept: %v", err)
			}
			f.addWorktree()
			f.want(f.run(), Built)
		})
	}
	// The files go while the index is being saved, leaving only what we wrote.
	t.Run("while saving", func(t *testing.T) {
		f := newFixture(t)
		onPoint("saved", 1, func() {
			for _, name := range []string{"a.go", "b.go", ".git"} {
				if err := os.Remove(filepath.Join(f.root, name)); err != nil {
					t.Error(err)
				}
			}
		})
		f.want(f.run(), RootGone)
		if _, err := os.Lstat(f.root); !os.IsNotExist(err) {
			t.Errorf("a directory was left behind: %v", err)
		}
	})
}

func TestBuildRootReplaced(t *testing.T) {
	f := newFixture(t)
	onPoint("first-pass", 1, func() { f.removeWorktree(); f.addWorktree() })
	f.want(f.run(), RootGone)
	f.wantClean()

	onPoint("hashed", 1, func() { f.removeWorktree(); f.addWorktree() })
	f.want(f.run(), RootGone)
	f.wantClean()
}

// wantClean checks that a new worktree got nothing from the one it replaced.
func (f *fixture) wantClean() {
	f.t.Helper()
	if _, err := os.Stat(irPath(f.root)); err == nil {
		f.t.Error("an index of the old worktree was saved into the new one")
	}
	if _, err := os.Stat(filepath.Join(f.root, "a.go")); err != nil {
		f.t.Errorf("the new worktree lost a file: %v", err)
	}
	if got := f.check(false); got != Start {
		f.t.Errorf("the new worktree: %q, want start", got)
	}
}

// TestBuildCrashAfterSave: ir.json was replaced but the store was not, so the
// earlier success no longer counts.
func TestBuildCrashAfterSave(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(), Built)
	f.write(filepath.Join(f.root, "c.go"), "package x\n\nfunc C() {}\n")
	if err := os.Remove(irPath(f.root)); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = recover() }()
		onPoint("saved", 1, func() { panic("crash") })
		f.run()
	}()
	if !f.indexed("c.go") {
		t.Fatal("precondition: the crash should come after the save")
	}
	f.age(firstCooldown)
	if got := f.check(true); got != Start {
		t.Errorf("after the cooldown: %q, want start", got)
	}
	f.want(f.run(), Built)
	if !f.stored("C") {
		t.Error("the store never got the index")
	}
}

func (f *fixture) stored(name string) bool {
	f.t.Helper()
	db, err := snapshot.Open(filepath.Join(f.home, "history.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	syms, err := db.SymbolsForLatestSnapshot(1)
	if err != nil {
		f.t.Fatal(err)
	}
	_, ok := syms[name]
	return ok
}

func TestBuildReusedPathStartsClean(t *testing.T) {
	f := newFixture(t)
	old := saveIndex
	saveIndex = func(*ir.IR, string) error { return ir.ErrTooLarge }
	t.Cleanup(func() { saveIndex = old })
	f.want(f.run(), TooBig)
	f.age(24 * time.Hour)
	if got := f.check(false); got != Cooldown {
		t.Errorf("too big, a day later: %q, want cooldown", got)
	}
	if got := Check(f.home, f.root, "v2", "", false); got != Start {
		t.Errorf("too big, next release: %q, want start", got)
	}
	saveIndex = old
	f.removeWorktree()
	f.addWorktree()
	if got := f.check(false); got != Start {
		t.Errorf("a new worktree at the same path: %q, want start", got)
	}
	f.want(f.run(), Built)
}

func TestBuildSymlinkedAiDir(t *testing.T) {
	f := newFixture(t)
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(f.root, ".ai")); err != nil {
		t.Fatal(err)
	}
	f.want(f.run(), Built)
	if _, err := os.Stat(filepath.Join(target, "ir.json")); err != nil {
		t.Errorf("no index behind the symlink: %v", err)
	}
}

func TestBuildRootWithoutGitKeepsIndex(t *testing.T) {
	f := newFixture(t)
	f.root = filepath.Join(f.home, "..", "plain")
	if err := os.Mkdir(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	f.root = filepath.Clean(f.root)
	f.write(filepath.Join(f.root, "a.go"), "package x\n\nfunc A() {}\n")
	f.want(f.run(), Built)
	if !f.indexed("a.go") {
		t.Error("the index was removed")
	}
	if got := f.check(true); got != Current {
		t.Errorf("after: %q, want current", got)
	}
}

// TestBuildSecondPassTimeoutKeepsFirst: when the locked pass runs out of time,
// the lock is released and the next round starts from what was already read.
func TestBuildSecondPassTimeoutKeepsFirst(t *testing.T) {
	f := newFixture(t)
	old := secondPassLimit
	secondPassLimit = time.Nanosecond
	t.Cleanup(func() { secondPassLimit = old })
	round := 0
	OnPoint = func(p string) {
		if p != "round" {
			return
		}
		if round++; round == 2 {
			free := make(chan struct{})
			go store.WithFileLock(store.RefreshLockPath(f.home, 1), func() { close(free) })
			select {
			case <-free:
			case <-time.After(5 * time.Second):
				t.Error("the refresh lock is still held between rounds")
			}
			secondPassLimit = old
		}
	}
	f.want(f.run(), Built)
	if round != 2 {
		t.Errorf("rounds = %d, want 2", round)
	}

	f = newFixture(t)
	secondPassLimit = time.Nanosecond
	f.want(f.run(), Failed)
	if s := f.state(); !strings.Contains(s.Detail, "second pass") {
		t.Errorf("detail = %q, want the second pass named", s.Detail)
	}
}

func TestBuildLimitOverridesBothPasses(t *testing.T) {
	oldFirst, oldSecond := firstPassLimit, secondPassLimit
	t.Cleanup(func() { firstPassLimit, secondPassLimit = oldFirst, oldSecond })
	firstPassLimit, secondPassLimit = time.Nanosecond, time.Nanosecond
	f := newFixture(t)
	opts := Options{StoreDir: f.home, Repo: "r", Root: f.root, Release: "v1", Limit: ir.Unbounded}
	f.want(Run(opts), Built)

	firstPassLimit, secondPassLimit = oldFirst, oldSecond
	f = newFixture(t)
	opts.StoreDir, opts.Root, opts.Limit = f.home, f.root, time.Nanosecond
	f.want(Run(opts), Failed)
	if s := f.state(); !strings.Contains(s.Detail, "first pass") {
		t.Errorf("detail = %q, want the first pass named", s.Detail)
	}
}

func TestBuildNotEnrolled(t *testing.T) {
	f := newFixture(t)
	got := Run(Options{StoreDir: f.home, Repo: "unknown", Root: f.root, Release: "v1"})
	f.want(got, Failed)
	if _, err := os.Stat(irPath(f.root)); err == nil {
		t.Error("an index was saved for a repo that is not enrolled")
	}
}

func (f *fixture) reindex() Result {
	r, _ := Reindex(Options{StoreDir: f.home, Repo: "r", Root: f.root, Release: "v1"})
	return r
}

// Reindex builds where Run would not: a current index, and after a failure.
func TestReindexAlwaysBuilds(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(), Built)
	f.want(f.run(), NotDue)
	f.want(f.reindex(), Built)

	old := firstPassLimit
	firstPassLimit = time.Nanosecond
	t.Cleanup(func() { firstPassLimit = old })
	f.want(f.reindex(), Failed)
	firstPassLimit = old
	f.want(f.run(), NotDue)
	f.want(f.reindex(), Built)
}

func TestReindexKeepsFileCap(t *testing.T) {
	f := newFixture(t)
	db, err := snapshot.Open(filepath.Join(f.home, "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnrollRepo("capped", f.root, f.root, 1); err != nil {
		t.Fatal(err)
	}
	db.Close()
	r, _ := Reindex(Options{StoreDir: f.home, Repo: "capped", Root: f.root, Release: "v1"})
	f.want(r, Built)
	if f.indexed("a.go") == f.indexed("b.go") {
		t.Error("want exactly one of the two files under a cap of 1")
	}
}

// reindexOpts is an unattended reindex of the worktree.
func (f *fixture) reindexOpts() Options {
	return Options{StoreDir: f.home, Repo: "r", Root: f.root, Release: "v1", Unattended: true}
}

func (f *fixture) wantSkipped(o Options, want bool) {
	f.t.Helper()
	if got := SkipReindex(o); got != want {
		f.t.Errorf("skipped = %v, want %v (%+v)", got, want, o)
	}
}

// failReindex runs o with a first pass that cannot finish, and during it calls
// meanwhile.
func (f *fixture) failReindex(o Options, meanwhile func()) {
	f.t.Helper()
	old := firstPassLimit
	defer func() { firstPassLimit, OnPoint = old, nil }()
	firstPassLimit = time.Nanosecond
	if meanwhile != nil {
		onPoint("round", 1, meanwhile)
	}
	r, _ := Reindex(o)
	f.want(r, Failed)
}

func TestSkipReindex(t *testing.T) {
	f := newFixture(t)
	o := f.reindexOpts()
	back := func(d time.Duration) {
		t.Helper()
		p, ok := readPause(o)
		if !ok {
			t.Fatal("no pause recorded")
		}
		p.At = p.At.Add(-d)
		if err := p.write(o); err != nil {
			t.Fatal(err)
		}
	}
	f.wantSkipped(o, false)
	f.failReindex(o, nil)
	f.wantSkipped(o, false)
	f.failReindex(o, nil)
	f.wantSkipped(o, true)
	newer := o
	newer.Release = "v2"
	f.wantSkipped(newer, false)
	back(25 * time.Hour)
	f.wantSkipped(o, false)
	f.failReindex(o, nil)
	f.wantSkipped(o, true)

	// The edit hook's build proves the root can be built.
	f.want(f.run(), Built)
	f.wantSkipped(o, false)

	f.failReindex(o, nil)
	f.failReindex(o, nil)
	ReindexOK(o)
	f.wantSkipped(o, false)
}

// A process killed partway never says so. The hourly job must not repeat that
// every hour, but Ctrl-C on a reindex someone typed is not a failure.
func TestSkipReindex_Killed(t *testing.T) {
	for _, unattended := range []bool{true, false} {
		f := newFixture(t)
		o := f.reindexOpts()
		o.Unattended = unattended
		f.failReindex(o, nil)
		f.failReindex(o, func() { f.wantSkipped(o, unattended) })
		f.wantSkipped(o, true)
	}
}

func TestSkipReindex_SuccessDuringAFailingBuild(t *testing.T) {
	f := newFixture(t)
	o := f.reindexOpts()
	f.failReindex(o, nil)
	f.failReindex(o, func() { ReindexOK(o) })
	f.wantSkipped(o, false)
}

func TestSkipReindex_EnrollmentsSharingARoot(t *testing.T) {
	f := newFixture(t)
	db, err := snapshot.Open(filepath.Join(f.home, "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnrollRepo("capped", f.home, f.root, 1); err != nil {
		t.Fatal(err)
	}
	db.Close()
	o, capped := f.reindexOpts(), f.reindexOpts()
	capped.Repo = "capped"
	f.failReindex(o, nil)
	f.failReindex(o, nil)
	f.wantSkipped(o, true)
	f.wantSkipped(capped, false)
	ReindexOK(capped)
	f.wantSkipped(o, true)
}

// The edit hook decides from its own record, which a failed reindex, having
// changed nothing, must leave alone.
func TestReindexFailureLeavesTheHookAlone(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(), Built)
	before := f.state()
	f.failReindex(f.reindexOpts(), func() {
		if got := f.state(); got != before {
			t.Errorf("during the build: state %+v, want %+v", got, before)
		}
	})
	if got := f.state(); got != before {
		t.Errorf("state %+v, want %+v", got, before)
	}
	if d := f.check(true); d != Current {
		t.Errorf("the next edit finds %q, want %q", d, Current)
	}
}

// Without the count nothing would stop the hourly job from repeating a long build
// that keeps being killed.
func TestReindex_UnattendedNeedsThePauseFile(t *testing.T) {
	f := newFixture(t)
	o := f.reindexOpts()
	// A directory in its place cannot be replaced by a file, even as root.
	if err := os.MkdirAll(filepath.Join(pausePath(o.StoreDir, o.Repo, o.Root), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	built := false
	OnPoint = func(string) { built = true }
	r, why := Reindex(o)
	f.want(r, Failed)
	if built || why == "" {
		t.Errorf("built = %v, reason %q; want it to stop first and say why", built, why)
	}
	o.Unattended = false
	r, _ = Reindex(o)
	f.want(r, Built)
}
