package indexbuild

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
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
	// An edit waiting for a locked part longer than this may be cut off before it
	// can update the index itself: its hook has 4 seconds for everything.
	slowLocked = 2 * time.Second
)

const (
	maxRounds = 3
	// lockPatience outlasts Check, which holds the build lock for an instant.
	lockPatience = 500 * time.Millisecond
)

// Result is how Run ended.
type Result string

const (
	Built    Result = "built"
	NotDue   Result = "not-due" // running elsewhere, already current, or cooling down
	RootGone Result = "root-gone"
	Failed   Result = "failed"
	TooBig   Result = "too-big"
)

// Options names the root to build and the enrollment it belongs to.
type Options struct {
	StoreDir string
	Repo     string
	Root     string
	Release  string
	Limit    time.Duration // replaces both passes' limits; 0 keeps them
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

	// base is the index already on disk, when a finished build left it; baseFile
	// identifies the file. Used to tell that a build changed nothing.
	base     *ir.IR
	baseFile os.FileInfo
}

// Run builds root's index and writes it to ir.json and the store.
//
// The slow first pass holds no lock that an edit waits for. The second, under
// the refresh lock, re-hashes every file and re-reads only what changed, so an
// edit made during the first pass is included.
func Run(o Options) Result {
	o.Root = filepath.Clean(o.Root)
	b := builder{Options: o}
	var err error
	if b.identity, b.hasGit, err = identify(o.Root); err != nil {
		return RootGone
	}
	if b.repo, err = b.enrollment(); err != nil {
		return Failed
	}
	if err := os.MkdirAll(filepath.Dir(statePath(o.StoreDir, o.Root)), 0o700); err != nil {
		return Failed
	}
	unlock, ok := lockForBuild(lockPath(o.StoreDir, o.Root))
	if !ok {
		return NotDue
	}
	defer unlock()

	head, _ := gitutil.Head(o.Root)
	baseFile, _ := os.Stat(irPath(o.Root))
	base, usable := load(o.Root)
	b.st = readState(o.StoreDir, o.Root, b.identity, o.Release)
	if b.st.decide(head, usable, time.Now()) != Start {
		return NotDue
	}
	if b.st.Built && usable {
		b.base, b.baseFile = base, baseFile
	}
	// Written first, so a build that is killed counts as a failure. Without it
	// nothing would stop every edit from starting another. Not Built until this
	// one ends: it may have replaced ir.json without reaching the store.
	b.st.Built = false
	b.st.Result, b.st.Detail, b.st.At = resultRunning, "", time.Now()
	b.st.Failures++
	if err := b.st.write(o.StoreDir); err != nil {
		return Failed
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
	return result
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
// them when x is nil, within limit. The file cap is the enrollment's, as for
// `repo reindex`, or the two would keep undoing each other.
func (b *builder) update(x *ir.IR, limit time.Duration) (*ir.IR, ir.Stats, error) {
	if b.Limit != 0 {
		limit = b.Limit
	}
	return ir.NewGenerator(ir.GeneratorConfig{GenerateTimeout: limit, FileCap: b.repo.FileCap}).Update(x, b.Root)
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
	for round := 1; round <= maxRounds; round++ {
		at("round")
		next, _, err := b.update(x, firstPassLimit)
		if b.rootChanged() {
			return RootGone, ""
		}
		if err != nil {
			return Failed, "first pass: " + err.Error()
		}
		if _, unreadable := missing(b.Root, x, next); unreadable != "" {
			return Failed, "cannot read " + unreadable
		}
		x = next
		at("first-pass")

		var result Result
		if x, result, detail = b.finish(x, round == maxRounds); result != "" {
			return result, detail
		}
	}
	return Failed, detail
}

// finish is the part that holds the refresh lock. An empty Result asks for
// another round, from the index it returns; last says there will be none.
func (b *builder) finish(x *ir.IR, last bool) (next *ir.IR, result Result, detail string) {
	// Opened before the lock and closed after it: closing can copy the whole
	// write-ahead log back.
	db, err := b.openStore()
	if err != nil {
		return x, Failed, "store: " + err.Error()
	}
	defer db.Close()

	store.WithFileLock(store.RefreshLockPath(b.StoreDir, b.repo.ID), func() {
		start := time.Now()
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
		gone, unreadable := missing(b.Root, x, y)
		if unreadable != "" || stats.RootUnreadable {
			result, detail = Failed, "cannot read "+filepath.Join(b.Root, unreadable)
			return
		}
		if gone != "" {
			// Perhaps `git worktree remove` at work: do not save half a tree.
			detail = "files disappeared during the build, such as " + gone
			return
		}
		// Perhaps `git worktree add` at work: look again. If files are still
		// arriving in the last round, save them but leave the next edit to build.
		complete := !hasNew(x, y)
		if !complete && !last {
			return
		}
		at("hashed")
		if result, detail = b.save(db, y, stats); result != Built {
			return
		}
		at("stored")
		if time.Since(start) > slowLocked {
			z, _, err := b.update(y, secondPassLimit)
			complete = complete && err == nil && z.RootHash == y.RootHash
		}
		b.st.Built, b.st.Head = complete, head
		b.st.Result, b.st.Detail, b.st.Failures, b.st.At = resultOK, "", 0, time.Now()
		_ = b.st.write(b.StoreDir)
	})
	return next, result, detail
}

// save writes y to ir.json and the store, or neither when it is what ir.json
// already holds. All worktrees of a repo share one snapshot, so writing this one
// again would drop names a sibling has added since.
func (b *builder) save(db *snapshot.DB, y *ir.IR, stats ir.Stats) (Result, string) {
	if b.base != nil && b.base.RootHash == y.RootHash {
		now, err := os.Stat(irPath(b.Root))
		if err == nil && os.SameFile(now, b.baseFile) && now.ModTime().Equal(b.baseFile.ModTime()) {
			return Built, ""
		}
	}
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
	if _, err := db.RollAutoSnapshot(b.repo.ID, "", b.Root, y); err != nil {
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

// missing returns a file that is in x but not in y because it no longer exists,
// and one because it cannot be reached; "" when there is none. One that is still
// there was dropped for another reason, such as having outgrown the size limit.
func missing(root string, x, y *ir.IR) (gone, unreadable string) {
	if x == nil {
		return "", ""
	}
	for path := range x.Files {
		if _, ok := y.Files[path]; ok {
			continue
		}
		_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path)))
		switch {
		case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			gone = path
		case err != nil:
			unreadable = path
		}
	}
	return gone, unreadable
}

// hasNew reports whether y holds a file that x does not.
func hasNew(x, y *ir.IR) bool {
	for path := range y.Files {
		if _, ok := x.Files[path]; !ok {
			return true
		}
	}
	return false
}
