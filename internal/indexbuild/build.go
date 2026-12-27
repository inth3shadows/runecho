package indexbuild

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inth3shadows/runecho/internal/gitutil"
	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
	"github.com/inth3shadows/runecho/internal/store"
)

// Variables only for tests.
var (
	firstPassLimit  = 5 * time.Minute
	secondPassLimit = 30 * time.Second // edits wait for the lock meanwhile
	saveIndex       = (*ir.IR).SaveReadable
)

const (
	maxRounds = 3
	// lockPatience outlasts Check, which holds the build lock for an instant.
	lockPatience = 500 * time.Millisecond
)

// Result is how Run ended.
type Result string

const (
	Built          Result = "built"
	NotDue         Result = "not-due" // running elsewhere, already current, or cooling down
	Busy           Result = "busy"    // Reindex only: running elsewhere
	RootGone       Result = "root-gone"
	Failed         Result = "failed"
	UpgradePending Result = "upgrade-pending"
	TooBig         Result = "too-big"
)

// Options names the root to build and the enrollment it belongs to.
type Options struct {
	StoreDir string
	Repo     string
	Root     string
	Release  string
	Limit    time.Duration // replaces both passes' limits; 0 keeps them

	Unattended bool // for Reindex: no one is there to stop it on purpose
}

// OnPoint, when set, is called at named points of a build. Nil outside tests.
var OnPoint func(point string)

func at(point string) {
	if OnPoint != nil {
		OnPoint(point)
	}
}

type builder struct {
	Options
	identity string
	hasGit   bool
	repo     *snapshot.Repo
	st       state
	reindex  bool
}

// Run builds root's index and writes it to ir.json and the store.
//
// The slow first pass holds no lock that an edit waits for. The second, under
// the refresh lock, re-hashes every file and re-reads only what changed, so an
// edit made during the first pass is included.
func Run(o Options) Result {
	result, _ := run(o, false)
	return result
}

// Reindex is Run for `repo reindex`, on the enrolled root itself. It builds even
// when the index is current or a build failed recently, keeps the enrollment's
// file cap, and records a reindex snapshot. The string says why it failed. Only
// success is recorded for the edit hook; failures count towards SkipReindex.
func Reindex(o Options) (Result, string) { return run(o, true) }

func run(o Options, reindex bool) (Result, string) {
	o.Root = filepath.Clean(o.Root)
	b := builder{Options: o, reindex: reindex}
	var err error
	if b.identity, b.hasGit, err = identify(o.Root); err != nil {
		return RootGone, err.Error()
	}
	if b.repo, err = b.enrollment(); err != nil {
		if errors.Is(err, snapshot.ErrUpgradePending) {
			return UpgradePending, err.Error()
		}
		return Failed, err.Error()
	}
	if err := os.MkdirAll(filepath.Dir(statePath(o.StoreDir, o.Root)), 0o700); err != nil {
		return Failed, err.Error()
	}
	unlock, ok := lockForBuild(lockPath(o.StoreDir, o.Root))
	if !ok {
		if reindex {
			return Busy, ""
		}
		return NotDue, ""
	}
	defer unlock()

	head, _ := gitutil.Head(o.Root)
	base, usable := load(o.Root)
	b.st = readState(o.StoreDir, o.Root, b.identity, o.Release)
	if reindex {
		return b.runReindex(base)
	}
	if b.st.decide(head, usable, time.Now()) != Start {
		return NotDue, ""
	}
	// Written first, so a build that is killed counts as a failure. Without it
	// nothing would stop every edit from starting another. Not Built until this
	// one ends: it may have replaced ir.json without reaching the store.
	b.st.Built = false
	b.st.Result, b.st.Detail, b.st.At = resultRunning, "", time.Now()
	b.st.Failures++
	if err := b.st.write(o.StoreDir); err != nil {
		return Failed, err.Error()
	}

	result, detail := b.build(base)
	switch result {
	case Built: // recorded under the refresh lock
	case RootGone:
		_ = os.Remove(statePath(o.StoreDir, o.Root))
	default:
		b.st.Result, b.st.Detail, b.st.At = resultFailed, detail, time.Now()
		if result == TooBig {
			b.st.Result = resultTooBig
		}
		_ = b.st.write(o.StoreDir)
	}
	return result, detail
}

func (b *builder) runReindex(base *ir.IR) (Result, string) {
	// Counted first when unattended, so that one that is killed counts too.
	if b.Unattended {
		if err := addFailure(b.Options, b.identity); err != nil {
			return Failed, err.Error()
		}
	}
	result, detail := b.build(base)
	if result == Failed || result == TooBig {
		// None recorded: another reindex succeeded meanwhile.
		if _, counted := readPause(b.Options); !b.Unattended || !counted {
			_ = addFailure(b.Options, b.identity)
		}
	}
	return result, detail
}

func lockForBuild(path string) (unlock func(), ok bool) {
	for deadline := time.Now().Add(lockPatience); ; time.Sleep(20 * time.Millisecond) {
		if unlock, ok = store.TryFileLock(path); ok || time.Now().After(deadline) {
			return unlock, ok
		}
	}
}

func irPath(root string) string { return filepath.Join(root, ".ai", "ir.json") }

// load returns root's index, and false when there is none in the current format.
func load(root string) (*ir.IR, bool) {
	x, err := ir.Load(irPath(root))
	if err != nil || x == nil || x.Version != ir.IRVersion {
		return nil, false
	}
	return x, true
}

// update re-hashes the root and re-reads the files that differ from x, or all of
// them when x is nil, within limit.
func (b *builder) update(x *ir.IR, limit time.Duration) (*ir.IR, ir.Stats, error) {
	if b.Limit != 0 {
		limit = b.Limit
	}
	config := ir.GeneratorConfig{GenerateTimeout: limit}
	if b.reindex {
		config.FileCap = b.repo.FileCap
	}
	return ir.NewGenerator(config).Update(x, b.Root)
}

func (b *builder) openStore() (*snapshot.DB, error) {
	path := filepath.Join(b.StoreDir, "history.db")
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	if finding, bad := snapshot.CorruptFinding(path); bad {
		return nil, fmt.Errorf("store is damaged: %s", finding)
	}
	return snapshot.OpenFast(path)
}

func (b *builder) enrollment() (*snapshot.Repo, error) {
	db, err := b.openStore()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	repo, err := db.GetRepoByName(b.Options.Repo)
	if err == nil && repo == nil {
		err = fmt.Errorf("%q is not enrolled", b.Options.Repo)
	}
	return repo, err
}

// rootChanged reports whether the directory the build began with is gone,
// replaced, or no longer a working tree.
func (b *builder) rootChanged() bool {
	id, _, err := identify(b.Root)
	return err != nil || id != b.identity
}

func (b *builder) build(x *ir.IR) (Result, string) {
	detail := ""
	for round := 0; round < maxRounds; round++ {
		at("round")
		next, _, err := b.update(x, firstPassLimit)
		if b.rootChanged() {
			return RootGone, ""
		}
		if err != nil {
			return Failed, "first pass: " + err.Error()
		}
		x = next
		at("first-pass")

		var result Result
		if x, result, detail = b.finish(x); result != "" {
			return result, detail
		}
	}
	return Failed, detail
}

// finish is the part that holds the refresh lock. An empty Result asks for
// another round, from the index it returns.
func (b *builder) finish(x *ir.IR) (next *ir.IR, result Result, detail string) {
	// Opened before the lock and closed after it: closing can copy the whole
	// write-ahead log back.
	db, err := b.openStore()
	if err != nil {
		if errors.Is(err, snapshot.ErrUpgradePending) {
			return x, UpgradePending, err.Error()
		}
		return x, Failed, "store: " + err.Error()
	}
	defer db.Close()

	store.WithFileLock(store.RefreshLockPath(b.StoreDir, b.repo.ID), func() {
		at("locked")
		// Read before the pass: a checkout during it then looks like a new HEAD.
		head, _ := gitutil.Head(b.Root)
		y, stats, err := b.update(x, secondPassLimit)
		if b.rootChanged() {
			next, result = x, RootGone
			return
		}
		if err != nil {
			next, detail = x, "second pass: "+err.Error()
			return
		}
		next = y
		if stats.RootUnreadable {
			result, detail = Failed, "cannot read "+b.Root
			return
		}
		if gone := vanished(b.Root, x, y); gone != "" {
			// Perhaps `git worktree remove` at work: do not save half a tree.
			detail = "files disappeared during the build, such as " + gone
			return
		}
		at("hashed")
		if result, detail = b.save(db, y, stats); result != Built {
			return
		}
		at("stored")
		b.st.Built, b.st.Head = true, head
		b.st.Result, b.st.Detail, b.st.Failures, b.st.At = resultOK, "", 0, time.Now()
		_ = b.st.write(b.StoreDir)
		ReindexOK(b.Options)
	})
	return next, result, detail
}

// save writes y to ir.json and the store. Always both, even when ir.json already
// holds y: that says nothing about the store, which a hook may have been cut off
// before writing, and which a reindex of another worktree may have replaced.
func (b *builder) save(db *snapshot.DB, y *ir.IR, stats ir.Stats) (Result, string) {
	err := saveIndex(y, irPath(b.Root))
	if err == nil {
		at("saved")
	}
	if b.rootChanged() {
		b.cleanUp()
		return RootGone, ""
	}
	if errors.Is(err, ir.ErrTooLarge) {
		return TooBig, "save: " + err.Error()
	}
	if err != nil {
		return Failed, "save: " + err.Error()
	}
	if b.reindex {
		_, _, err = db.SaveReindexSnapshot(b.repo.ID, "", b.Root, y)
	} else {
		_, err = db.RollAutoSnapshot(b.repo.ID, "", b.Root, y)
	}
	if err != nil {
		return Failed, "store: " + err.Error()
	}
	_ = db.TouchRepo(b.repo.ID, time.Now(), stats.ParseErrors, stats.SupportedSeen)
	return Built, ""
}

// cleanUp removes an index saved into a root that was removed or replaced
// meanwhile. The refresh lock is held, so no hook can have written it. A working
// tree that is gone apart from it goes too, or `git worktree add` refuses the path.
func (b *builder) cleanUp() {
	ir.RemoveSaved(b.Root)
	if _, err := os.Lstat(filepath.Join(b.Root, ".git")); b.hasGit && errors.Is(err, os.ErrNotExist) {
		if fi, err := os.Lstat(b.Root); err == nil && fi.IsDir() {
			_ = os.Remove(b.Root) // fails, harmlessly, unless empty
		}
	}
}

// vanished returns a file that is in x but not in y because it no longer exists,
// or "". One that is still there was dropped for another reason, such as having
// outgrown the size limit.
func vanished(root string, x, y *ir.IR) string {
	for path := range x.Files {
		if _, ok := y.Files[path]; ok {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path))); errors.Is(err, os.ErrNotExist) {
			return path
		}
	}
	return ""
}
