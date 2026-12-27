package snapshot

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inth3shadows/runecho/internal/store"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	ErrUpgradePending    = errors.New("store upgrade pending")
	ErrUpgradeBusy       = errors.New("store busy")
	ErrUpgradeInProgress = errors.New("store upgrade in progress")
)

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

func checkHeavyStep(q queryer, path string) error {
	var exists bool
	if err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='files')").Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	var populated bool
	if err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM files)").Scan(&populated); err != nil {
		return err
	}
	if populated {
		return fmt.Errorf("%w: %s", ErrUpgradePending, UpgradeMessage(path))
	}
	return nil
}

// upgradeState is the record beside the store. From is the version the attempt
// started at, so one that died after its heavy step committed can be finished.
type upgradeState struct {
	Status string    `json:"status"` // running, failed or success
	At     time.Time `json:"at"`
	Error  string    `json:"error,omitempty"`
	From   int       `json:"from"`
	// Cleanup is why the file was not compacted after a successful upgrade.
	Cleanup   string    `json:"cleanup,omitempty"`
	CleanupAt time.Time `json:"cleanup_at,omitzero"`
}

// upgradeRetryAfter spaces the sweep's retries of work that failed. The
// explicit command ignores it.
const upgradeRetryAfter = 24 * time.Hour

// tooSoon distrusts a future stamp, as NeedsCheck does: a clock that was wrong
// when the attempt failed must not block the sweep until that date.
func tooSoon(at time.Time) bool {
	age := time.Since(at)
	return age >= 0 && age < upgradeRetryAfter
}

func readUpgrade(path string) (upgradeState, error) {
	var state upgradeState
	data, err := os.ReadFile(path + ".upgrade.json")
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if json.Unmarshal(data, &state) != nil {
		// Only retry timing lives here. A damaged record must not block every
		// later upgrade, so it counts as no record.
		return upgradeState{}, nil
	}
	return state, nil
}

func writeUpgrade(path string, state upgradeState) error {
	if state.Status == "" { // back to no record
		err := os.Remove(path + ".upgrade.json")
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return store.AtomicWriteFile(path+".upgrade.json", data)
}

// UpgradeMessage is what every caller shows while an upgrade is pending. The
// guard adds it to each edit, so it stays short whatever the error was.
func UpgradeMessage(path string) string {
	msg := "symbol checks are off until the store is upgraded by the next hourly job (if installed) or now with `runecho-ir store upgrade`"
	if _, bad := CorruptFinding(path); bad {
		return msg + ". The store is damaged and cannot be upgraded: restore a backup first (`runecho-ir store upgrade` prints the steps)"
	}
	if state, err := readUpgrade(path); err == nil && state.Status == "failed" {
		msg += fmt.Sprintf(". Last failure: %s. Next hourly retry: %s", state.Error, state.At.Add(upgradeRetryAfter).Format(time.RFC3339))
	}
	return msg
}

func upgradeCopies(path string) []os.FileInfo {
	var copies []os.FileInfo
	names, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", "pre-v*.db"))
	for _, name := range names {
		if info, err := os.Stat(name); err == nil && info.Mode().IsRegular() {
			copies = append(copies, info)
		}
	}
	return copies
}

// OldUpgradeCopies lists the copies upgrades left more than a week ago, for
// doctor after a passing check of the live store. Upgrades never delete them.
func OldUpgradeCopies(path string) []os.FileInfo {
	state, err := readUpgrade(path)
	if err != nil || state.Status != "success" {
		return nil
	}
	var old []os.FileInfo
	for _, info := range upgradeCopies(path) {
		if time.Since(info.ModTime()) > 7*24*time.Hour {
			old = append(old, info)
		}
	}
	return old
}

type UpgradeResult struct {
	Upgraded bool
	Warning  string
}

var freeBytes = diskFree
var vacuumUpgrade = (*DB).Vacuum

func busy(err error) bool {
	var e sqliteCoder
	return errors.As(err, &e) && (e.Code()&255 == sqlite3.SQLITE_BUSY || e.Code()&255 == sqlite3.SQLITE_LOCKED)
}

// heavyPending reports whether opens are refusing the store at version current.
func (db *DB) heavyPending(current int) (bool, error) {
	for v := current + 1; v <= len(migrations); v++ {
		if heavy[v] {
			err := checkHeavyStep(db.conn, db.path)
			if errors.Is(err, ErrUpgradePending) {
				return true, nil
			}
			return false, err
		}
	}
	return false, nil
}

// lockUpgrade serializes upgraders with a SQLite write lock on a file of its
// own: the store cannot hold one, because VACUUM INTO refuses to run inside a
// transaction. store.TryFileLock is not used because it reports success when it
// cannot lock, and two upgraders could then run at once.
func lockUpgrade(path string) (release func(), err error) {
	conn, err := sql.Open("sqlite", storeDSN(path+".upgrade.lock"))
	if err != nil {
		return nil, err
	}
	tx, err := conn.Begin()
	if err == nil {
		// BEGIN IMMEDIATE on a file we may not write succeeds and locks nothing.
		if _, err = tx.Exec("PRAGMA user_version = 1"); err != nil {
			_ = tx.Rollback()
		}
	}
	if err != nil {
		conn.Close()
		if busy(err) {
			return nil, ErrUpgradeInProgress
		}
		return nil, fmt.Errorf("lock %s.upgrade.lock: %w", path, err)
	}
	return func() { _ = tx.Rollback(); conn.Close() }, nil
}

// Upgrade is called only by the hourly sweep and store upgrade. Light-only
// migrations still belong to ordinary opens, including the sweep's checked open.
//
// It can be killed at any point, and the store's own version says where it got
// to. Still at the attempt's From: the store is intact and the next call starts
// over. Past it: a heavy step committed, and the next call finishes the rest.
// So a record whose From the store has passed is never replaced by an older one.
func Upgrade(path string, sweep bool) (result UpgradeResult, err error) {
	if sweep && len(heavy) == 0 {
		return result, nil
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, nil
		}
		return result, err
	}
	conn, err := sql.Open("sqlite", storeDSN(path))
	if err != nil {
		return result, err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	db := &DB{conn: conn, path: path}

	// Errors up to the first record are returned and not recorded: they say
	// nothing about an attempt, and must not erase what an earlier one left.
	unrecorded := func(err error) error {
		switch {
		case busy(err):
			return ErrUpgradeBusy
		case damaged(err):
			// The queries here can hit damage before the full check does.
			if cerr := db.checkIntegrity(path); cerr != nil {
				err = cerr
			}
			return restoreHint(path, err)
		}
		return err
	}
	if err := db.setPragmas(); err != nil { // first, for its busy_timeout
		return result, unrecorded(err)
	}
	look := func() (current int, pending bool, state upgradeState, err error) {
		if current, err = db.version(); err != nil {
			return
		}
		if pending, err = db.heavyPending(current); err != nil {
			return
		}
		state, err = readUpgrade(path)
		return
	}
	owed := func(current int, state upgradeState) bool {
		switch state.Status {
		case "running", "failed":
			return current > state.From
		case "success":
			return state.Cleanup != "" && !(sweep && tooSoon(state.CleanupAt))
		}
		return false
	}
	current, pending, state, err := look()
	if err != nil {
		return result, unrecorded(err)
	}
	if !pending && !owed(current, state) {
		return result, nil // the usual case takes no lock
	}
	release, err := lockUpgrade(path)
	if err != nil {
		return result, err
	}
	defer release()
	if current, pending, state, err = look(); err != nil { // a peer may have finished
		return result, unrecorded(err)
	}

	if !pending {
		if !owed(current, state) {
			return result, nil
		}
		if state.Status != "success" {
			// The heavy step committed, then the attempt died or a later step failed.
			// Not migrate(true): there is no fresh copy for another heavy step.
			if err := db.migrate(false); err != nil {
				return result, unrecorded(err)
			}
			result.Upgraded = true
		}
		result.Warning = db.finishUpgrade(state)
		return result, nil
	}

	if state.Status == "running" && state.From == current { // we hold the lock, so its process is gone
		state.Status, state.Error = "failed", "previous upgrade interrupted"
		if err := writeUpgrade(path, state); err != nil {
			return result, err
		}
	}
	if sweep && state.Status == "failed" && tooSoon(state.At) {
		return result, fmt.Errorf("waiting: %s", UpgradeMessage(path))
	}

	attempt := upgradeState{Status: "running", At: time.Now().UTC(), From: current}
	if err := writeUpgrade(path, attempt); err != nil {
		return result, err
	}
	copied, err := db.runUpgrade(current)
	if err != nil {
		if now, verr := db.version(); verr != nil || now != current {
			// A step committed, or we cannot tell. Keep the copy and the record,
			// so the next call finishes.
			if busy(err) {
				return result, ErrUpgradeBusy
			}
		} else {
			// The store is as it was, so the copy made a moment ago adds nothing,
			// unless a page went bad in between.
			if copied != "" && !damaged(err) {
				err = errors.Join(err, removeStoreFiles(copied))
			}
			switch {
			case busy(err): // not a failure
				return result, errors.Join(ErrUpgradeBusy, writeUpgrade(path, state))
			case errors.Is(err, ErrIntegrityFailed):
				// checkIntegrity recorded the damage. A restored store must not
				// wait for a failure of the damaged one.
				if state.Status != "success" {
					state = upgradeState{}
				}
				return result, errors.Join(restoreHint(path, err), writeUpgrade(path, state))
			}
		}
		if damaged(err) {
			err = restoreHint(path, err)
		}
		attempt.Status, attempt.Error = "failed", shortError(err)
		return result, errors.Join(err, writeUpgrade(path, attempt))
	}
	result.Upgraded = true
	result.Warning = db.finishUpgrade(attempt)
	return result, nil
}

// newCopyName never names an existing file. Upgrades do not replace or delete a
// copy an earlier run left: the store may have been restored since, and then
// that copy can be the only one with the newest history.
func newCopyName(path string, current int) string {
	base := filepath.Join(filepath.Dir(path), "backups", fmt.Sprintf("pre-v%d-%s", current+1, time.Now().UTC().Format("20060102T150405")))
	name := base + ".db"
	for i := 2; ; i++ {
		if _, err := os.Lstat(name); errors.Is(err, os.ErrNotExist) || i > 1000 {
			return name
		}
		name = fmt.Sprintf("%s-%d.db", base, i)
	}
}

func damaged(err error) bool {
	var e sqliteCoder
	return errors.Is(err, ErrIntegrityFailed) ||
		errors.As(err, &e) && (e.Code()&255 == sqlite3.SQLITE_CORRUPT || e.Code()&255 == sqlite3.SQLITE_NOTADB)
}

// restoreHint names the -wal file because SQLite would replay the damaged
// store's log into the restored one.
func restoreHint(path string, err error) error {
	return fmt.Errorf("%w — to restore: stop other runecho processes, delete %s-wal and %s-shm, replace %s with the newest good copy in %s, then re-run",
		err, path, path, path, filepath.Dir(DefaultBackupPath(path)))
}

// runUpgrade makes the copy and runs the steps. An error leaves the store at
// the version of the last step that committed. copied is the copy's path once
// it is complete.
func (db *DB) runUpgrade(current int) (copied string, err error) {
	if err := db.checkIntegrity(db.path); err != nil {
		return "", err
	}
	if _, err := db.TruncateWAL(); err != nil {
		return "", err
	}
	name := newCopyName(db.path, current)
	// Before measuring: a killed attempt's partial file can be the reason there
	// is too little space.
	if err := removeStoreFiles(copyTemp(name)); err != nil {
		return "", err
	}
	if err := checkSpace(db.path); err != nil {
		return "", err
	}
	if err := db.upgradeCopy(name, current); err != nil {
		return "", err
	}
	return name, db.migrate(true)
}

// finishUpgrade compacts the upgraded store and records the success. A VACUUM
// that failed is recorded as owed: otherwise one lock at the wrong moment would
// leave the file at its peak size. An unfinished checkpoint is only reported,
// because SQLite completes it later by itself (see TruncateWAL).
func (db *DB) finishUpgrade(state upgradeState) string {
	if state.Status != "success" {
		state.Status, state.Error, state.At = "success", "", time.Now().UTC()
	}
	state.Cleanup, state.CleanupAt = "", time.Time{}
	vacuumErr := vacuumUpgrade(db)
	if vacuumErr != nil {
		state.Cleanup, state.CleanupAt = shortError(vacuumErr), time.Now().UTC()
	}
	truncated, walErr := db.TruncateWAL()
	if !truncated && walErr == nil {
		walErr = errors.New("WAL checkpoint busy; its space is freed later")
	}
	if err := errors.Join(vacuumErr, walErr, writeUpgrade(db.path, state)); err != nil {
		return err.Error()
	}
	return ""
}

// shortError is one bounded line: quick_check alone can return kilobytes.
func shortError(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	if r := []rune(line); len(r) > 200 {
		line = string(r[:200]) + "..."
	}
	return line
}

func checkSpace(path string) error {
	free, err := freeBytes(path)
	if err != nil {
		// Unsupported platforms cannot preflight space. SQLite will still report a full disk.
		return nil
	}
	var size uint64
	for _, p := range []string{path, path + "-wal"} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) && p != path {
			continue
		}
		if err != nil {
			return err
		}
		size += uint64(info.Size())
	}
	need := size + (size+1)/2
	if free < need {
		hint := ""
		if copies := upgradeCopies(path); len(copies) > 0 {
			var used int64
			for _, c := range copies {
				used += c.Size()
			}
			hint = fmt.Sprintf(" (%d bytes are in pre-v*.db copies from earlier upgrades in backups/, which you can delete)", used)
		}
		return fmt.Errorf("insufficient free space: need %d bytes, have %d%s", need, free, hint)
	}
	return nil
}

// removeStoreFiles removes a database file and what a killed writer left beside it.
func removeStoreFiles(path string) error {
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyTemp(dest string) string { return filepath.Join(filepath.Dir(dest), "pre-upgrade.tmp") }

func (db *DB) upgradeCopy(dest string, version int) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	tmp := copyTemp(dest)
	if err := removeStoreFiles(tmp); err != nil {
		return err
	}
	defer removeStoreFiles(tmp)
	// VACUUM INTO accepts an empty file and keeps its mode, so the copy is
	// owner-only from its first byte, even if this process is killed.
	if err := os.WriteFile(tmp, nil, 0600); err != nil {
		return err
	}
	if err := db.BackupTo(tmp); err != nil {
		return err
	}
	if err := checkCopy(tmp, version); err != nil {
		return fmt.Errorf("check upgrade backup: %w", err)
	}
	return os.Rename(tmp, dest)
}

// checkCopy reports a bad copy without wrapping ErrIntegrityFailed, which means
// the store itself is damaged.
func checkCopy(path string, version int) error {
	conn, err := sql.Open("sqlite", storeDSN(path))
	if err != nil {
		return err
	}
	defer conn.Close()
	db := &DB{conn: conn}
	if err := db.integrityCheck(); err != nil {
		return errors.New(shortError(err))
	}
	if got, err := db.version(); err != nil || got != version {
		return fmt.Errorf("copy is at version %d, want %d (%v)", got, version, err)
	}
	return nil
}
