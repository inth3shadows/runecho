// Package indexbuild builds a worktree's index outside the edit hook (#580). The
// hook has 4 seconds, and a first build of a large repo takes minutes, so the
// hook asks Check whether a build is due and starts one in a separate process,
// which calls Run.
package indexbuild

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inth3shadows/runecho/internal/store"
)

const (
	firstCooldown = 10 * time.Minute
	laterCooldown = time.Hour
)

// Decision is what Check found.
type Decision string

const (
	Start    Decision = "start"
	Current  Decision = "current"
	Running  Decision = "running"
	Cooldown Decision = "cooldown" // a recent build failed, or can never succeed
)

// Results a state file records.
const (
	resultRunning = "running" // with no process holding the lock: it crashed
	resultOK      = "ok"
	resultFailed  = "failed"
	resultTooBig  = "too-big"
)

// state is what is remembered about one root's builds, in
// <store>/index-builds/<hash of root>.json.
type state struct {
	Root     string    `json:"root"`
	Identity string    `json:"identity"`
	Release  string    `json:"release"`
	Built    bool      `json:"built"` // a build of this root has finished
	Head     string    `json:"head"`  // commit it was built at, "" if unknown
	Result   string    `json:"result"`
	Detail   string    `json:"detail,omitempty"`
	Failures int       `json:"failures"` // in a row; a running build counts as one
	At       time.Time `json:"at"`
}

func statePath(storeDir, root string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return filepath.Join(storeDir, "index-builds", hex.EncodeToString(sum[:16])+".json")
}

func lockPath(storeDir, root string) string { return statePath(storeDir, root) + ".lock" }

// identify describes the directory at root, so that a worktree removed and
// re-created at the same path is not taken for the old one: inodes are reused,
// but a linked worktree's .git file is new. A .git directory's own time changes
// with every commit, so only its presence counts.
func identify(root string) (id string, hasGit bool, err error) {
	fi, err := os.Stat(root)
	if err != nil {
		return "", false, err
	}
	if !fi.IsDir() {
		return "", false, fmt.Errorf("%s is not a directory", root)
	}
	git := "none"
	if g, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
		hasGit, git = true, "dir"
		if g.Mode().IsRegular() {
			git = fmt.Sprint(g.ModTime().UnixNano())
		}
	}
	return fileID(fi) + "/" + git, hasGit, nil
}

// readState returns root's state, or an empty one when there is none that
// applies to this directory and release.
func readState(storeDir, root, identity, release string) state {
	fresh := state{Root: root, Identity: identity, Release: release}
	b, err := os.ReadFile(statePath(storeDir, root))
	if err != nil {
		return fresh
	}
	var s state
	if json.Unmarshal(b, &s) != nil || s.Root != root || s.Identity != identity || s.Release != release {
		return fresh
	}
	return s
}

func (s state) write(storeDir string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return store.AtomicWriteFile(statePath(storeDir, s.Root), b)
}

// decide ignores whether a build is running; see Check.
func (s state) decide(head string, usable bool, now time.Time) Decision {
	switch s.Result {
	case resultTooBig:
		return Cooldown
	case resultRunning, resultFailed:
		wait := firstCooldown
		if s.Failures > 1 {
			wait = laterCooldown
		}
		// A time in the future is a clock that was set back, not a cooldown.
		if age := now.Sub(s.At); age >= 0 && age < wait {
			return Cooldown
		}
	}
	if !usable || !s.Built || (head != "" && head != s.Head) {
		return Start
	}
	return Current
}

// Check decides whether root needs a build. usable says whether its ir.json can
// be read; head is the checked-out commit, "" when unknown. A usable index still
// needs one after a merge, rebase or branch switch, or names it brought in stay
// unknown.
func Check(storeDir, root, release, head string, usable bool) Decision {
	root = filepath.Clean(root)
	identity, _, err := identify(root)
	if err != nil {
		return Current // the root is gone: nothing to build
	}
	s := readState(storeDir, root, identity, release)
	d := s.decide(head, usable, time.Now())
	if d == Start || s.Result == resultRunning {
		unlock, free := store.TryFileLock(lockPath(storeDir, root))
		if !free {
			return Running
		}
		unlock()
	}
	return d
}
