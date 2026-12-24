package indexbuild

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/inth3shadows/runecho/internal/store"
)

const reindexPause = 24 * time.Hour

// pause counts the failures in a row of one enrollment's reindexes. It is kept
// apart from state, which the edit hook decides from: a failed reindex changed
// nothing there. It exists only while there are failures.
type pause struct {
	Root     string    `json:"root"`
	Repo     string    `json:"repo"`
	Identity string    `json:"identity"`
	Release  string    `json:"release"`
	Failures int       `json:"failures"`
	At       time.Time `json:"at"`
}

func pausePath(storeDir, repo, root string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + filepath.Clean(root)))
	return filepath.Join(storeDir, "index-builds", hex.EncodeToString(sum[:16])+".pause.json")
}

// readPause returns false when nothing is recorded for this directory and
// release.
func readPause(o Options) (p pause, ok bool) {
	b, err := os.ReadFile(pausePath(o.StoreDir, o.Repo, o.Root))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return pause{}, false
	}
	identity, _, err := identify(filepath.Clean(o.Root))
	if err != nil || p.Identity != identity || p.Release != o.Release {
		return pause{}, false
	}
	return p, true
}

func (p pause) write(o Options) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return store.AtomicWriteFile(pausePath(o.StoreDir, o.Repo, o.Root), b)
}

func addFailure(o Options, identity string) {
	p, _ := readPause(o)
	_ = pause{Root: filepath.Clean(o.Root), Repo: o.Repo, Identity: identity, Release: o.Release,
		Failures: p.Failures + 1, At: time.Now()}.write(o)
}

// SkipReindex reports whether unattended reindexes should leave this enrollment
// alone: its last two both failed even with Reindex's longer limit, the latest
// within a day.
func SkipReindex(o Options) bool {
	p, ok := readPause(o)
	age := time.Since(p.At)
	return ok && p.Failures > 1 && age >= 0 && age < reindexPause
}

// ReindexOK forgets an enrollment's failed reindexes.
func ReindexOK(o Options) { _ = os.Remove(pausePath(o.StoreDir, o.Repo, o.Root)) }

// Prune deletes what is remembered about roots that no longer exist.
func Prune(storeDir string) {
	dir := filepath.Join(storeDir, "index-builds")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		var r struct{ Root, Repo string }
		if err != nil || json.Unmarshal(b, &r) != nil {
			continue
		}
		isState := path == statePath(storeDir, r.Root)
		if !isState && path != pausePath(storeDir, r.Repo, r.Root) {
			continue
		}
		if _, err := os.Stat(r.Root); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !isState {
			_ = os.Remove(path)
			continue
		}
		if unlock, ok := store.TryFileLock(lockPath(storeDir, r.Root)); ok {
			_ = os.Remove(path)
			_ = os.Remove(lockPath(storeDir, r.Root))
			unlock()
		}
	}
}
