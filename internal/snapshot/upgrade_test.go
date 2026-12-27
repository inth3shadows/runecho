package snapshot

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func upgradeFixture(t *testing.T, step migration) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.conn.Exec("INSERT INTO snapshots VALUES(1,'','','','','',NULL); INSERT OR IGNORE INTO contents VALUES(1,x'00',0,0); INSERT INTO files(snapshot_id,path,content_hash,content_id) VALUES(1,'keep','hash',1)")
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	old := migrations
	t.Cleanup(func() { migrations = old; SchemaVersion = len(old); delete(heavy, len(old)+1) })
	migrations = append(migrations, step)
	SchemaVersion = len(migrations)
	heavy[SchemaVersion] = true
	return path
}

// copiesOf returns the paths of the copies upgrades of path left.
func copiesOf(t *testing.T, path string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", "pre-v*.db"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func checkVersion(t *testing.T, path string, want int) {
	t.Helper()
	db, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	var file string
	if err = db.conn.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != want {
		t.Fatalf("%s: v%d want %d (%v)", path, v, want, err)
	}
	if err = db.conn.QueryRow("SELECT path FROM files").Scan(&file); err != nil || file != "keep" {
		t.Fatalf("file %q: %v", file, err)
	}
}

func TestHeavyGate(t *testing.T) {
	for name, open := range map[string]func(string) (*DB, error){"checked": Open, "fast": OpenFast} {
		t.Run(name, func(t *testing.T) {
			path := upgradeFixture(t, func(tx *sql.Tx) error { return nil })
			if _, err := open(path); !errors.Is(err, ErrUpgradePending) || !strings.Contains(err.Error(), "runecho-ir store upgrade") {
				t.Fatal(err)
			}
			checkVersion(t, path, SchemaVersion-1)
			db, err := OpenForBackup(path)
			if err != nil {
				t.Fatal(err)
			}
			copyPath := path + ".copy"
			if err = db.BackupTo(copyPath); err != nil {
				t.Fatal(err)
			}
			if _, err = db.conn.Exec("DELETE FROM files"); err != nil {
				t.Fatal(err)
			}
			db.Close()
			checkVersion(t, copyPath, SchemaVersion-1)
			for _, p := range []string{path, path + ".new"} {
				db, err = open(p)
				if err != nil {
					t.Fatal(err)
				}
				var version int
				if err := db.conn.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != SchemaVersion {
					t.Fatal(version, err)
				}
				db.Close()
			}
		})
	}
}

func TestUpgradeCopy(t *testing.T) {
	path := upgradeFixture(t, func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE upgraded AS SELECT zeroblob(1000000) AS b")
		return err
	})
	// A peer keeps the WAL file in place, as a running runecho-mcp does.
	peer, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	result, err := Upgrade(path, false)
	if err != nil || !result.Upgraded || result.Warning != "" {
		t.Fatal(result, err)
	}
	checkVersion(t, path, SchemaVersion)
	state, err := readUpgrade(path)
	if err != nil || state.Status != "success" || state.At.IsZero() {
		t.Fatal(state, err)
	}
	copies := copiesOf(t, path)
	if len(copies) != 1 {
		t.Fatal(copies)
	}
	// Before anything opens the copy: an open would set the mode itself.
	if f, err := os.Stat(copies[0]); err != nil || (runtime.GOOS != "windows" && f.Mode().Perm() != 0600) {
		t.Fatal(f, err)
	}
	checkVersion(t, copies[0], SchemaVersion-1)
	if f, err := os.Stat(path + "-wal"); err != nil || f.Size() != 0 {
		t.Fatalf("WAL not truncated: %v %v", f, err)
	}
	if r, err := Upgrade(path, true); err != nil || r.Upgraded {
		t.Fatal(r, err)
	}
}

func TestUpgradeFailure(t *testing.T) {
	fail := true
	path := upgradeFixture(t, func(tx *sql.Tx) error {
		if fail {
			_, _ = tx.Exec("DELETE FROM files")
			return errors.New("step broke" + strings.Repeat(" long", 500) + "\nmore")
		}
		return nil
	})
	if _, err := Upgrade(path, false); err == nil {
		t.Fatal("expected failure")
	}
	checkVersion(t, path, SchemaVersion-1)
	fail = false
	if _, err := Upgrade(path, true); err == nil || !strings.Contains(err.Error(), "waiting") || !strings.Contains(err.Error(), "step broke") {
		t.Fatal(err)
	}
	state, _ := readUpgrade(path)
	if len(state.Error) > 250 {
		t.Fatalf("the guard adds this to every edit: %d bytes", len(state.Error))
	}
	if state.Status != "failed" || !strings.Contains(UpgradeMessage(path), state.At.Add(24*time.Hour).Format(time.RFC3339)) {
		t.Fatal(state)
	}
	if r, err := Upgrade(path, false); err != nil || !r.Upgraded {
		t.Fatal(r, err)
	}
}

func TestUpgradeKilled(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	dir := filepath.Join(filepath.Dir(path), "backups")
	if err := writeUpgrade(path, upgradeState{Status: "running", At: time.Now(), From: SchemaVersion - 1}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pre-upgrade.tmp"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(dir, fmt.Sprintf("pre-v%d-20200101T000000.db", SchemaVersion))
	if err := os.WriteFile(kept, []byte("the killed run's copy"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Upgrade(path, true); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatal(err)
	}
	if _, err := Upgrade(path, false); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "the killed run's copy" {
		t.Fatal("an earlier run's copy was touched", err)
	}
	for _, c := range copiesOf(t, path) {
		if c != kept {
			checkVersion(t, c, SchemaVersion-1)
		}
	}
}

func TestUpgradeBusy(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	db, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = Upgrade(path, true); !errors.Is(err, ErrUpgradeBusy) {
		t.Fatal(err)
	}
	if state, err := readUpgrade(path); err != nil || state.Status != "" {
		t.Fatal(state, err)
	}
}

func TestUpgradeConcurrent(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	path := upgradeFixture(t, func(*sql.Tx) error { close(entered); <-release; return nil })
	done := make(chan error, 1)
	go func() { _, err := Upgrade(path, true); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("first upgrader exited before step: %v", err)
	}
	_, err := Upgrade(path, false)
	close(release)
	if first := <-done; first != nil {
		t.Fatal(first)
	}
	if !errors.Is(err, ErrUpgradeInProgress) {
		t.Fatal(err)
	}
}

func TestUpgradeDiskAndVacuum(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	probe, vac := freeBytes, vacuumUpgrade
	defer func() { freeBytes, vacuumUpgrade = probe, vac }()
	freeBytes = func(string) (uint64, error) { return 0, nil }
	if _, err := Upgrade(path, false); err == nil || !strings.Contains(err.Error(), "space") {
		t.Fatal(err)
	}
	checkVersion(t, path, SchemaVersion-1)
	freeBytes = probe
	vacuumUpgrade = func(*DB) error { return errors.New("vacuum failed") }
	if r, err := Upgrade(path, false); err != nil || !strings.Contains(r.Warning, "vacuum failed") {
		t.Fatal(r, err)
	}
	checkVersion(t, path, SchemaVersion)

	// The next call finds nothing pending but still owes the compaction.
	calls := 0
	vacuumUpgrade = func(*DB) error { calls++; return nil }
	for i := 0; i < 2; i++ {
		if r, err := Upgrade(path, true); err != nil || r.Upgraded || r.Warning != "" {
			t.Fatal(r, err)
		}
	}
	if calls != 0 {
		t.Fatalf("the sweep retried a failed vacuum %d times within a day", calls)
	}
	owed, err := readUpgrade(path)
	if err != nil {
		t.Fatal(err)
	}
	owed.CleanupAt = owed.CleanupAt.Add(-25 * time.Hour)
	if err := writeUpgrade(path, owed); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if r, err := Upgrade(path, true); err != nil || r.Upgraded || r.Warning != "" {
			t.Fatal(r, err)
		}
	}
	if calls != 1 {
		t.Fatalf("vacuum retried %d times, want 1", calls)
	}
	if s, err := readUpgrade(path); err != nil || s.Status != "success" || s.Cleanup != "" {
		t.Fatal(s, err)
	}
}

func TestUpgradeDamagedState(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	if err := os.WriteFile(path+".upgrade.json", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if r, err := Upgrade(path, true); err != nil || !r.Upgraded {
		t.Fatal(r, err)
	}
}

func TestLightBeforeHeavy(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	delete(heavy, SchemaVersion)
	migrations = append(migrations, func(*sql.Tx) error { t.Fatal("heavy step ran"); return nil })
	SchemaVersion = len(migrations)
	heavy[SchemaVersion] = true
	defer delete(heavy, SchemaVersion)
	if _, err := OpenFast(path); !errors.Is(err, ErrUpgradePending) {
		t.Fatal(err)
	}
	checkVersion(t, path, SchemaVersion-1)
}

func TestUpgradeBackupRequired(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { t.Fatal("ran without backup"); return nil })
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "backups"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Upgrade(path, false); err == nil {
		t.Fatal("backup should fail")
	}
	checkVersion(t, path, SchemaVersion-1)
	if s, err := readUpgrade(path); err != nil || s.Status != "failed" || s.Error == "" {
		t.Fatal(s, err)
	}
}

func TestUpgradeRetryAfterDay(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	if err := writeUpgrade(path, upgradeState{Status: "failed", At: time.Now().Add(-25 * time.Hour), Error: "old failure"}); err != nil {
		t.Fatal(err)
	}
	if r, err := Upgrade(path, true); err != nil || !r.Upgraded {
		t.Fatal(r, err)
	}
	state, err := readUpgrade(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := OldUpgradeCopies(path); len(got) != 0 {
		t.Fatal("a new copy must not be offered", got)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	earlier := filepath.Join(filepath.Dir(path), "backups", "pre-v2-20200101T000000.db")
	if err := os.WriteFile(earlier, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, p := range copiesOf(t, path) {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if got := OldUpgradeCopies(path); len(got) != 2 {
		t.Fatal(got)
	}
	state.Status = "failed" // the copy may be what the user needs
	if err := writeUpgrade(path, state); err != nil {
		t.Fatal(err)
	}
	if got := OldUpgradeCopies(path); len(got) != 0 {
		t.Fatal(got)
	}
}

// A kill, or a later step's failure, after the heavy step committed must not
// lose the compaction, the copy's record or the caller's reindex.
func TestUpgradeResumesAfterCommit(t *testing.T) {
	for _, status := range []string{"running", "failed"} {
		t.Run(status, func(t *testing.T) {
			path := upgradeFixture(t, func(*sql.Tx) error { return nil })
			lightFails := true
			migrations = append(migrations, func(*sql.Tx) error {
				if lightFails {
					return errors.New("light step broke")
				}
				return nil
			})
			SchemaVersion = len(migrations)
			if _, err := Upgrade(path, true); err == nil {
				t.Fatal("light step should have failed")
			}
			state, err := readUpgrade(path)
			if err != nil || state.Status != "failed" {
				t.Fatal(state, err)
			}
			state.Status = status
			if err := writeUpgrade(path, state); err != nil {
				t.Fatal(err)
			}
			lightFails = false
			if r, err := Upgrade(path, true); err != nil || !r.Upgraded || r.Warning != "" {
				t.Fatal(r, err)
			}
			checkVersion(t, path, SchemaVersion)
			state, err = readUpgrade(path)
			if err != nil || state.Status != "success" || state.Error != "" {
				t.Fatal(state, err)
			}
			copies := copiesOf(t, path)
			if len(copies) != 1 {
				t.Fatal(copies)
			}
			checkVersion(t, copies[0], SchemaVersion-2)
			if r, err := Upgrade(path, false); err != nil || r.Upgraded {
				t.Fatal(r, err)
			}
		})
	}
}

// Each stage of a retry, seen from inside it.
func TestUpgradeRetryStages(t *testing.T) {
	var path string
	backups := func() []os.DirEntry {
		files, err := os.ReadDir(filepath.Join(filepath.Dir(path), "backups"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		return files
	}
	steps := 0
	path = upgradeFixture(t, func(*sql.Tx) error {
		steps++
		if files := backups(); len(files) != 1 {
			t.Errorf("step ran with %v in backups, want the copy alone", files)
		}
		return errors.New("step broke")
	})
	probe := freeBytes
	defer func() { freeBytes = probe }()
	freeBytes = func(p string) (uint64, error) {
		if s, err := readUpgrade(p); err != nil || s.Status != "running" || s.From != SchemaVersion-1 {
			t.Errorf("attempt not recorded before the work: %+v %v", s, err)
		}
		if files := backups(); len(files) != 0 {
			t.Errorf("space measured beside the failed attempt's copy: %v", files)
		}
		return 1 << 40, nil
	}
	for i := 0; i < 2; i++ {
		if _, err := Upgrade(path, false); err == nil {
			t.Fatal("expected failure")
		}
	}
	if steps != 2 {
		t.Fatal(steps)
	}
}

func TestUpgradeKeepsOriginalCopy(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	from := SchemaVersion - 1
	migrations = append(migrations, func(*sql.Tx) error { return errors.New("second heavy step broke") })
	SchemaVersion = len(migrations)
	heavy[SchemaVersion] = true
	defer delete(heavy, SchemaVersion)
	for i := 0; i < 2; i++ {
		if _, err := Upgrade(path, false); err == nil {
			t.Fatal("expected failure")
		}
	}
	// The second attempt started at the next version and undid its own copy.
	copies := copiesOf(t, path)
	if len(copies) != 1 {
		t.Fatal(copies)
	}
	checkVersion(t, copies[0], from)
}

// damageIndex overwrites an index root page and returns the good bytes. Only
// quick_check looks at idx_snapshots_session; idx_files_snapshot answers queries.
func damageIndex(t *testing.T, path, index string) []byte {
	t.Helper()
	db, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	var page, size int64
	if err := db.conn.QueryRow("SELECT rootpage FROM sqlite_master WHERE name=?", index).Scan(&page); err != nil {
		t.Fatal(err)
	}
	if err := db.conn.QueryRow("PRAGMA page_size").Scan(&size); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TruncateWAL(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), good...)
	for i := (page - 1) * size; i < page*size; i++ {
		bad[i] = 0xff
	}
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	return good
}

func TestUpgradeDamagedStore(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { t.Error("ran on a damaged store"); return nil })
	good := damageIndex(t, path, "idx_snapshots_session")
	// A failure recorded for the damaged store must not make the restored one wait.
	if err := writeUpgrade(path, upgradeState{Status: "failed", At: time.Now(), Error: "old failure"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Upgrade(path, false); !errors.Is(err, ErrIntegrityFailed) || !strings.Contains(err.Error(), "restore") {
		t.Fatal(err)
	}
	if _, recorded := CorruptFinding(path); !recorded {
		t.Fatal("damage not recorded")
	}
	if msg := UpgradeMessage(path); !strings.Contains(msg, "damaged") || len(msg) > 400 {
		t.Fatal(msg)
	}
	if s, err := readUpgrade(path); err != nil || s.Status != "" {
		t.Fatal("damage recorded as a failed upgrade", s, err)
	}
	// Any checked open clears the damage marker; that must not bring the wait back.
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	if err := os.WriteFile(path, good, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); !errors.Is(err, ErrUpgradePending) {
		t.Fatal(err)
	}
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")
	if err := os.WriteFile(path, good, 0600); err != nil {
		t.Fatal(err)
	}
	migrations[len(migrations)-1] = func(*sql.Tx) error { return nil }
	if r, err := Upgrade(path, true); err != nil || !r.Upgraded {
		t.Fatal("a restored store must upgrade at once", r, err)
	}
}

// Any command's checked open can be what finds the damage.
func TestOpenDamageClearsFailedUpgrade(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	good := damageIndex(t, path, "idx_snapshots_session")
	if err := writeUpgrade(path, upgradeState{Status: "failed", At: time.Now(), From: SchemaVersion - 1, Error: "old failure"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); !errors.Is(err, ErrIntegrityFailed) {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	if err := os.WriteFile(path, good, 0600); err != nil {
		t.Fatal(err)
	}
	if r, err := Upgrade(path, true); err != nil || !r.Upgraded {
		t.Fatal("the restored store waited", r, err)
	}
}

func TestUpgradeLockUnavailable(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { t.Error("ran without the lock"); return nil })
	if err := os.Mkdir(path+".upgrade.lock", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Upgrade(path, false); err == nil || errors.Is(err, ErrUpgradeInProgress) {
		t.Fatal(err)
	}
	checkVersion(t, path, SchemaVersion-1)
}

func TestUpgradeCopyRefusesOtherVersion(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	db, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dest := filepath.Join(filepath.Dir(path), "backups", "x.db")
	if err := db.upgradeCopy(dest, SchemaVersion); err == nil {
		t.Fatal("copy at the wrong version accepted")
	}
	if files, err := os.ReadDir(filepath.Dir(dest)); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestCheckCopyDamaged(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	if err := checkCopy(path, SchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	damageIndex(t, path, "idx_snapshots_session")
	if err := checkCopy(path, SchemaVersion-1); err == nil || errors.Is(err, ErrIntegrityFailed) {
		t.Fatal(err)
	}
}

func TestUpgradeFutureFailure(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	if err := writeUpgrade(path, upgradeState{Status: "failed", At: time.Now().AddDate(1, 0, 0), Error: "old failure"}); err != nil {
		t.Fatal(err)
	}
	if r, err := Upgrade(path, true); err != nil || !r.Upgraded {
		t.Fatal(r, err)
	}
}

func TestUpgradeBusyKeepsFailure(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	want := upgradeState{Status: "failed", At: time.Now().UTC().Add(-25 * time.Hour).Truncate(time.Second), Error: "old failure"}
	if err := writeUpgrade(path, want); err != nil {
		t.Fatal(err)
	}
	db, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := Upgrade(path, true); !errors.Is(err, ErrUpgradeBusy) {
		t.Fatal(err)
	}
	if got, err := readUpgrade(path); err != nil || got != want {
		t.Fatal(got, err)
	}
}

func TestUpgradeSpace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	for _, p := range []string{path, path + "-wal"} {
		if err := os.WriteFile(p, make([]byte, 1000), 0600); err != nil {
			t.Fatal(err)
		}
	}
	probe := freeBytes
	defer func() { freeBytes = probe }()
	for free, ok := range map[uint64]bool{2999: false, 3000: true} {
		freeBytes = func(string) (uint64, error) { return free, nil }
		if err := checkSpace(path); (err == nil) != ok {
			t.Fatal(free, err)
		}
	}
}

// The first file can arrive while an open waits for the write lock.
func TestHeavyGateRecheckedUnderLock(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { t.Error("heavy step ran in an ordinary open"); return nil })
	db, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.conn.Exec("DELETE FROM files"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := OpenFast(path); done <- err }()
	time.Sleep(500 * time.Millisecond) // long enough to pass the first check and wait
	if _, err := tx.Exec("INSERT OR IGNORE INTO contents VALUES(1,x'00',0,0); INSERT INTO files(snapshot_id,path,content_hash,content_id) VALUES(1,'keep','hash',1)"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrUpgradePending) {
		t.Fatal(err)
	}
}

func TestOpenForBackupOtherStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := OpenForBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := db.version(); err != nil || v != SchemaVersion {
		t.Fatal("a new store must get its schema, as with Open", v, err)
	}
	if _, err := db.conn.Exec(fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := OpenForBackup(path); !errors.Is(err, ErrSchemaNewer) {
		t.Fatal(err)
	}
	if _, err := Upgrade(path, false); !errors.Is(err, ErrSchemaNewer) {
		t.Fatal(err)
	}
}

type fakeBusy struct{}

func (fakeBusy) Error() string { return "database is locked" }
func (fakeBusy) Code() int     { return 5 }

// Whatever goes wrong at whichever stage, one later call must finish the job.
func TestUpgradeFaultAtEveryStage(t *testing.T) {
	probe, vac := freeBytes, vacuumUpgrade
	defer func() { freeBytes, vacuumUpgrade = probe, vac }()
	for _, stage := range []string{"space", "heavy", "light", "vacuum"} {
		for _, kind := range []string{"busy", "error", "kill"} {
			t.Run(stage+"/"+kind, func(t *testing.T) {
				fault := true
				at := func(here string) error {
					if !fault || here != stage {
						return nil
					}
					switch kind {
					case "busy":
						return fakeBusy{}
					case "kill":
						panic("killed")
					}
					return errors.New("broke")
				}
				vacuums := 0
				step := func(name string) migration {
					return func(tx *sql.Tx) error {
						if fault && name == stage && kind == "kill" {
							_ = tx.Rollback() // what the OS does for a dead process
						}
						return at(name)
					}
				}
				path := upgradeFixture(t, step("heavy"))
				from := SchemaVersion - 1
				migrations = append(migrations, step("light"))
				SchemaVersion = len(migrations)
				freeBytes = func(string) (uint64, error) {
					// diskFree errors are ignored by design, so only a kill or no space matter here.
					if err := at("space"); err != nil {
						return 0, nil
					}
					return 1 << 40, nil
				}
				vacuumUpgrade = func(db *DB) error {
					if err := at("vacuum"); err != nil {
						return err
					}
					vacuums++
					return db.Vacuum()
				}
				func() {
					defer func() { _ = recover() }()
					_, _ = Upgrade(path, true)
				}()
				committed := stage == "light" || stage == "vacuum"
				state, err := readUpgrade(path)
				if err != nil {
					t.Fatal(err)
				}
				if kind == "busy" && stage == "heavy" && state.Status != "" {
					t.Fatalf("busy recorded: %+v", state)
				}
				fault = false
				// Past the commit the sweep finishes by itself. Before it, a real
				// failure makes the sweep wait, so use the explicit command.
				r, err := Upgrade(path, committed && stage != "vacuum")
				if err != nil || r.Warning != "" {
					t.Fatal(r, err)
				}
				state, err = readUpgrade(path)
				if err != nil || state.Status != "success" || state.Cleanup != "" || vacuums != 1 {
					t.Fatalf("%+v vacuums=%d %v", state, vacuums, err)
				}
				checkVersion(t, path, SchemaVersion)
				// Only a killed run leaves its copy behind.
				want := 1
				if stage == "heavy" && kind == "kill" {
					want = 2
				}
				files, err := os.ReadDir(filepath.Join(filepath.Dir(path), "backups"))
				if err != nil || len(files) != want {
					t.Fatal(files, err)
				}
				for _, c := range copiesOf(t, path) {
					if err := checkCopy(c, from); err != nil {
						t.Fatal(err)
					}
				}
				if r, err := Upgrade(path, true); err != nil || r != (UpgradeResult{}) {
					t.Fatal("work left over", r, err)
				}
			})
		}
	}
}

func TestUpgradeLeftoversDoNotCountAsUsedSpace(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	tmp := filepath.Join(filepath.Dir(path), "backups", "pre-upgrade.tmp")
	if err := os.Mkdir(filepath.Dir(tmp), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := freeBytes
	defer func() { freeBytes = probe }()
	freeBytes = func(string) (uint64, error) {
		if _, err := os.Stat(tmp); err == nil {
			return 0, nil
		}
		return 1 << 40, nil
	}
	if r, err := Upgrade(path, false); err != nil || !r.Upgraded {
		t.Fatal(r, err)
	}
}

func TestUpgradeReadOnlyLockFile(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { t.Error("ran without the lock"); return nil })
	lock := path + ".upgrade.lock"
	if err := os.WriteFile(lock, nil, 0400); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(lock, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Log("mode bits do not deny writes here; nothing to check")
		migrations[len(migrations)-1] = func(*sql.Tx) error { return nil }
		return
	}
	if _, err := Upgrade(path, false); err == nil {
		t.Fatal("upgraded without a lock")
	}
}

// Damage can surface in the version and files queries, before the full check.
func TestUpgradeDamageFoundEarly(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { t.Error("ran on a damaged store"); return nil })
	damageIndex(t, path, "idx_files_snapshot")
	if _, err := Upgrade(path, true); !errors.Is(err, ErrIntegrityFailed) || !strings.Contains(err.Error(), "restore") {
		t.Fatal(err)
	}
	if _, recorded := CorruptFinding(path); !recorded {
		t.Fatal("damage not recorded")
	}
}

// A peer with a newer schema can move the store on while a step waits, and then
// the version cannot be read. That must not count as "nothing committed".
func TestUpgradeUnreadableVersionKeepsCopy(t *testing.T) {
	path := upgradeFixture(t, func(*sql.Tx) error { return nil })
	migrations = append(migrations, func(tx *sql.Tx) error {
		_ = tx.Rollback()
		peer, err := sql.Open("sqlite", path)
		if err != nil {
			return err
		}
		defer peer.Close()
		if _, err := peer.Exec("PRAGMA user_version = 99"); err != nil {
			return err
		}
		return fakeBusy{}
	})
	SchemaVersion = len(migrations)
	if _, err := Upgrade(path, false); !errors.Is(err, ErrUpgradeBusy) {
		t.Fatal(err)
	}
	if s, err := readUpgrade(path); err != nil || s.Status != "running" || len(copiesOf(t, path)) != 1 {
		t.Fatal(s, copiesOf(t, path), err)
	}
}

func pathsIn(t *testing.T, path string) (rows []string) {
	t.Helper()
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r, err := conn.Query("SELECT path FROM files ORDER BY path")
	if err != nil {
		return nil // damaged
	}
	defer r.Close()
	for r.Next() {
		var s string
		if err := r.Scan(&s); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, s)
	}
	return rows
}

// Faults mixed with a user restoring an older backup: every pair of events, then
// one explicit call. That call must finish the upgrade, and the newest history
// must survive somewhere: the upgrader may never decide a copy is redundant.
func TestUpgradeNeverLosesHistory(t *testing.T) {
	var stage, kind string
	fault := func(name string) migration {
		return func(tx *sql.Tx) error {
			if stage != name {
				return nil
			}
			if kind == "kill" {
				_ = tx.Rollback()
				panic("killed")
			}
			if kind == "busy" {
				return fakeBusy{}
			}
			return errors.New("broke")
		}
	}
	probe, vac := freeBytes, vacuumUpgrade
	defer func() { freeBytes, vacuumUpgrade = probe, vac }()
	freeBytes = func(string) (uint64, error) { return 1 << 40, nil }
	vacuumUpgrade = func(db *DB) error {
		if stage == "vacuum" {
			panic("killed")
		}
		return db.Vacuum()
	}
	call := func(path string, sweep bool) (r UpgradeResult, err error) {
		defer func() { _ = recover() }()
		return Upgrade(path, sweep)
	}
	events := []string{"heavy/error", "heavy/kill", "heavy/busy", "light/error", "light/kill", "light/busy", "vacuum/kill", "sweep", "damage", "restore"}
	for _, first := range events {
		for _, second := range events {
			t.Run(first+"+"+second, func(t *testing.T) {
				path := upgradeFixture(t, fault("heavy"))
				migrations = append(migrations, fault("light"))
				SchemaVersion = len(migrations)
				older := path + ".older"
				db, err := OpenForBackup(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := db.BackupTo(older); err != nil {
					t.Fatal(err)
				}
				if _, err := db.conn.Exec("INSERT OR IGNORE INTO contents VALUES(1,x'00',0,0); INSERT INTO files(snapshot_id,path,content_hash,content_id) VALUES(1,'newest','hash',1)"); err != nil {
					t.Fatal(err)
				}
				db.Close()
				restore := func() {
					b, err := os.ReadFile(older)
					if err != nil {
						t.Fatal(err)
					}
					_ = os.Remove(path + "-wal")
					_ = os.Remove(path + "-shm")
					if err := os.WriteFile(path, b, 0600); err != nil {
						t.Fatal(err)
					}
				}
				isDamaged, copied := false, false
				holders := func() (n int) {
					for _, p := range append(copiesOf(t, path), path) {
						if (p != path || !isDamaged) && len(pathsIn(t, p)) == 2 {
							n++
						}
					}
					return n
				}
				for _, e := range []string{first, second} {
					switch e {
					case "damage":
						if !isDamaged {
							damageIndex(t, path, "idx_snapshots_session")
							isDamaged = true
						}
					case "restore":
						restore()
						isDamaged = false
					case "sweep":
						before := holders()
						_, _ = call(path, true)
						if before > 0 && holders() == 0 {
							t.Fatal("newest history lost")
						}
					default:
						before := holders()
						stage, kind, _ = strings.Cut(e, "/")
						_, _ = call(path, false)
						stage = ""
						if before > 0 && holders() == 0 {
							t.Fatal("newest history lost")
						}
					}
				}
				if isDamaged {
					if _, err := call(path, false); !errors.Is(err, ErrIntegrityFailed) {
						// Damage on a store already upgraded is not this code's to find.
						if s, _ := readUpgrade(path); s.Status != "success" {
							t.Fatal(err)
						}
					}
					restore()
				}
				copied = holders() > 0
				if r, err := call(path, false); err != nil || r.Warning != "" {
					t.Fatal(r, err)
				}
				if copied && holders() == 0 {
					t.Fatal("newest history lost")
				}
				if s, err := readUpgrade(path); err != nil || s.Status != "success" || s.Cleanup != "" {
					t.Fatal(s, err)
				}
				db, err = OpenFast(path)
				if err != nil {
					t.Fatal(err)
				}
				db.Close()
				if len(copiesOf(t, path)) == 0 {
					t.Fatal("no copy of the store from before the upgrade")
				}
			})
		}
	}
}
