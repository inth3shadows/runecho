package snapshot

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrIntegrityFailed marks a PRAGMA quick_check that ran and reported damage —
// as opposed to the check failing to run (a lock, an I/O error), which says
// nothing about the store and must not be recorded as corruption.
var ErrIntegrityFailed = errors.New("integrity check failed")

// The whole-file quick_check is too slow for every open (#441), so its outcome
// is recorded next to the store instead, where any open can read it for the
// price of a stat:
//   - <store>.corrupt: written when a checked Open finds damage, removed when
//     one passes. Fast opens never refuse on it — that would lock out the
//     tools needed to diagnose and recover (doctor, runecho-mcp, a restore).
//     Callers surface it (CorruptFinding) or re-check first (NeedsCheck).
//   - <store>.checked: touched when a checked Open passes, so NeedsCheck can
//     re-run the scan once it is stale — periodic detection on every install,
//     not only those with the opt-in hourly job.
func corruptMarkerPath(path string) string { return path + ".corrupt" }
func checkedStampPath(path string) string  { return path + ".checked" }

// CorruptFinding reports whether the store's last checked Open found damage,
// with that finding's first line. A marker that exists but cannot be read
// still counts: absence is the only all-clear.
func CorruptFinding(path string) (string, bool) {
	if _, err := os.Lstat(corruptMarkerPath(path)); errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	b, err := os.ReadFile(corruptMarkerPath(path))
	if err != nil {
		return fmt.Sprintf("marker %s unreadable: %v", corruptMarkerPath(path), err), true
	}
	detail, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	return detail, true
}

// NeedsCheck reports whether the next open should run the full quick_check:
// the last check found damage (so a repaired or restored store gets cleared),
// no check has ever passed, or the last pass is older than maxAge.
func NeedsCheck(path string, maxAge time.Duration) bool {
	if _, bad := CorruptFinding(path); bad {
		return true
	}
	fi, err := os.Stat(checkedStampPath(path))
	if err != nil {
		return true
	}
	age := time.Since(fi.ModTime())
	return age < 0 || age > maxAge // a stamp from the future (clock skew) is not trusted
}

// tightenStorePerms best-effort restricts the store DB (and its WAL/SHM
// sidecars) to owner-only 0600 and the store dir to 0700. The dir's MkdirAll at
// the creation sites won't tighten a pre-existing loose dir, and modernc creates
// the DB file at the umask default (often 0644). The store aggregates repo paths
// and symbol structure across ALL enrolled repos, so on a shared host it must
// not be world-readable. Best-effort: a chmod failure (odd filesystem) must not
// fail an otherwise-valid open.
func tightenStorePerms(path string) {
	_ = os.Chmod(filepath.Dir(path), 0700)
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(p, 0600)
	}
}

// DB wraps a SQLite connection for snapshot storage.
type DB struct {
	conn *sql.DB
	path string
}

// storeDSN builds the sqlite DSN for the store. _txlock=immediate makes every
// transaction begin with BEGIN IMMEDIATE (acquire the write lock up front)
// instead of database/sql's default deferred BEGIN. This serializes concurrent
// writers/migrators at BEGIN so — combined with migrate()'s re-read of
// user_version under the lock — two runecho processes opening the same store at
// once can't both run the same schema step and hit a hard "duplicate column"
// error (issue #107 F12). Every one of the store's transactions is a write, so
// eager locking costs no read concurrency. modernc splits the DSN on the first
// '?', passing the path literally (store paths never contain '?'), so no
// URI-encoding is needed even for paths with spaces.
func storeDSN(path string) string { return path + "?_txlock=immediate" }

// Open opens (or creates) the snapshot DB at path, sets pragmas, and migrates schema.
func Open(path string) (*DB, error) {
	return openChecked(path, false)
}

// OpenForBackup is Open for a caller that only copies the store: a pending heavy
// upgrade is no reason to refuse a backup, so the copy keeps the old version.
func OpenForBackup(path string) (*DB, error) {
	return openChecked(path, true)
}

func openChecked(path string, forBackup bool) (*DB, error) {
	conn, err := sql.Open("sqlite", storeDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}

	// Single writer — avoid "database is locked" on WAL.
	conn.SetMaxOpenConns(1)

	db := &DB{conn: conn, path: path}
	if err := db.setPragmas(); err != nil {
		conn.Close()
		return nil, err
	}
	if err := db.checkIntegrity(path); err != nil {
		conn.Close()
		return nil, err
	}
	err = db.migrate(false)
	if forBackup && errors.Is(err, ErrUpgradePending) {
		err = nil
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	tightenStorePerms(path)
	return db, nil
}

// OpenFast opens the snapshot DB without Open's PRAGMA quick_check, which reads
// the whole file and so scales with it (~3 s at ~0.9 GiB). It is the open for
// every hot or incremental path: the guard hooks and pre-commit, runecho-mcp
// (#438), the PostToolUse refresh, and runecho-ir's read and small-write
// commands, including the per-commit background reindex (#441). A read over a
// corrupt page usually yields a query error, but damage quick_check would catch
// can also make a read silently skip rows until the next checked open finds it.
// Checked opens (Open) remain for what copies, bulk-deletes from, or sweeps the
// store — backup, prune, repo rm, the hourly `reindex --all` — and for any
// runecho-ir command once NeedsCheck says the last pass is stale or found
// damage. OpenFast itself never refuses on a recorded finding; callers that
// should say so use CorruptFinding. Health (doctor, MCP health) also scans on
// demand. Pragmas and migration (cheap when the schema is current) still apply.
func OpenFast(path string) (*DB, error) {
	conn, err := sql.Open("sqlite", storeDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	conn.SetMaxOpenConns(1)

	db := &DB{conn: conn, path: path}
	if err := db.setPragmas(); err != nil {
		conn.Close()
		return nil, err
	}
	if err := db.migrate(false); err != nil {
		conn.Close()
		return nil, err
	}
	tightenStorePerms(path)
	return db, nil
}

// Reopen opens a store for reading in a process that outlives it, runecho-mcp.
// It writes nothing: no new store, no migration, no switch to WAL. The file can
// be in the middle of a restore, and the WAL of a store started there would be
// replayed over the restored copy. (If the file vanishes just before SQLite opens
// it, SQLite leaves a zero-byte one, which has no WAL and holds nothing.)
func Reopen(path string) (*DB, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("open store: %s is empty", path)
	}
	conn, err := sql.Open("sqlite", storeDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	conn.SetMaxOpenConns(1)
	db := &DB{conn: conn, path: path}
	if err := db.reopened(); err != nil {
		conn.Close()
		return nil, err
	}
	return db, nil
}

// reopened checks that the store can be read as it is.
func (db *DB) reopened() error {
	if _, err := db.conn.Exec("PRAGMA busy_timeout=5000"); err != nil {
		return err
	}
	current, err := db.version()
	if err != nil || current == len(migrations) {
		return err
	}
	if current == 0 {
		return fmt.Errorf("open store: %s has no schema", db.path)
	}
	for v := current + 1; v <= len(migrations); v++ {
		if heavy[v] {
			if err := checkHeavyStep(db.conn, db.path); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("the store is at schema version %d and this server needs %d: run `runecho-ir repo list` to update it", current, len(migrations))
}

// checkIntegrity runs integrityCheck and records the outcome beside the store,
// for NeedsCheck and CorruptFinding.
func (db *DB) checkIntegrity(path string) error {
	if err := db.integrityCheck(); err != nil {
		if errors.Is(err, ErrIntegrityFailed) {
			if werr := os.WriteFile(corruptMarkerPath(path),
				[]byte(time.Now().UTC().Format(time.RFC3339)+" "+err.Error()+"\n"), 0600); werr != nil {
				err = fmt.Errorf("%w (and recording it failed: %v)", err, werr)
			}
			// Whoever finds the damage: once restored, the store must not wait
			// out a failed upgrade of the damaged one.
			if state, _ := readUpgrade(path); state.Status == "failed" {
				_ = writeUpgrade(path, upgradeState{})
			}
		}
		return err
	}
	// Passed: clear any earlier finding and stamp the pass for NeedsCheck.
	_ = os.Remove(corruptMarkerPath(path))
	_ = os.WriteFile(checkedStampPath(path), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0600)
	return nil
}

// integrityCheck runs PRAGMA quick_check (cheaper than integrity_check, sufficient
// for catching corruption on open). Durability guarantee: never copy, bulk-delete
// from, or sweep past a corrupt DB; reads fail on corrupt pages they touch, and a
// failed check is recorded for every later open (corruptMarkerPath).
func (db *DB) integrityCheck() error {
	result, err := db.quickCheck()
	if err != nil {
		return err
	}
	return classifyQuickCheck(result)
}

// quickCheck runs PRAGMA quick_check and returns ALL its result rows joined by
// newlines. It can return one row per problem; reading only the first let an
// I/O row there hide real damage reported in a later row, which
// classifyQuickCheck's "damage wins" rule must see. Stepping past the first
// row can itself fail with SQLITE_CORRUPT/NOTADB — that is a finding, so it is
// appended as a result line (classified as damage); any other error means the
// check did not finish and is returned as an error.
func (db *DB) quickCheck() (string, error) {
	var out []string
	// The driver runs the first step inside Query, so its error is handled
	// exactly like rows.Err() — see foldQuickCheck.
	finish := func(err error) (string, error) { return foldQuickCheck(out, err) }
	rows, err := db.conn.Query("PRAGMA quick_check")
	if err != nil {
		return finish(err)
	}
	defer rows.Close()
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return finish(err)
		}
		out = append(out, r)
	}
	return finish(rows.Err())
}

// sqliteCoder is what *sqlite.Error (modernc) exposes: the SQLite result code.
type sqliteCoder interface {
	Code() int
}

// foldQuickCheck turns the rows a quick_check produced, and the error that
// ended it early (nil if it finished), into its result. SQLITE_CORRUPT/NOTADB
// is itself a finding, appended as a damage line; any other error ends the
// check early, but damage rows already read still stand ("damage wins"); with
// none, the check did not run and the error is returned. Pure for testing.
func foldQuickCheck(rows []string, err error) (string, error) {
	if err == nil {
		return strings.Join(rows, "\n"), nil
	}
	var c sqliteCoder
	if errors.As(err, &c) && (c.Code()&0xff == 11 || c.Code()&0xff == 26) { // SQLITE_CORRUPT, SQLITE_NOTADB
		return strings.Join(append(rows, err.Error()), "\n"), nil
	}
	if len(rows) > 0 && !(len(rows) == 1 && rows[0] == "ok") {
		return strings.Join(rows, "\n"), nil
	}
	return "", fmt.Errorf("quick_check: %w", err)
}

var quickCheckErrCode = regexp.MustCompile(`error code=(\d+)`)

// ClassifyIntegrity interprets a raw PRAGMA quick_check result the way Open
// does: nil for "ok", an error wrapping ErrIntegrityFailed for damage, and a
// plain error when the check could not read the store (I/O, out of memory).
// For callers like doctor that run quick_check themselves (Health).
func ClassifyIntegrity(result string) error { return classifyQuickCheck(result) }

// DefaultBackupPath is where `runecho-ir backup` writes by default and where
// every restore hint points: backups/history-backup.db beside the store.
func DefaultBackupPath(storePath string) string {
	return filepath.Join(filepath.Dir(storePath), "backups", "history-backup.db")
}

// classifyQuickCheck turns a quick_check result into an error. quick_check
// reports a page it could not READ as a result row ("unable to get the page.
// error code=266"), not as an error; an I/O or out-of-memory code there says
// the check could not run, not that the store is damaged, so it must not be
// recorded as corruption (ErrIntegrityFailed).
func classifyQuickCheck(result string) error {
	if result == "ok" {
		return nil
	}
	// Damage wins: any finding line that is not an unreadable-page I/O/NOMEM
	// line is a positive finding, whatever else the result also mentions.
	ioOnly := false
	for _, line := range strings.Split(result, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "*** in database") {
			continue
		}
		if m := quickCheckErrCode.FindStringSubmatch(line); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && (n&0xff == 10 || n&0xff == 7) { // SQLITE_IOERR, SQLITE_NOMEM
				ioOnly = true
				continue
			}
		}
		return fmt.Errorf("%w: %s", ErrIntegrityFailed, result)
	}
	if ioOnly {
		return fmt.Errorf("quick_check could not read the store: %s", result)
	}
	return fmt.Errorf("%w: %s", ErrIntegrityFailed, result)
}

// BackupTo writes an atomic, consistent single-file backup using VACUUM INTO.
// The destination must not already exist (SQLite requirement).
func (db *DB) BackupTo(path string) error {
	if _, err := db.conn.Exec("VACUUM INTO ?", path); err != nil {
		return fmt.Errorf("vacuum into %q: %w", path, err)
	}
	return nil
}

// Vacuum rebuilds the live store file in place, returning space freed by
// deletes to the filesystem. Sibling of BackupTo, which vacuums into a new
// file; this one has no destination.
//
// Outside a heavy upgrade this is opt-in. A full VACUUM rewrites every live
// page — order of minutes on a multi-gigabyte store — and needs free disk
// roughly twice the file: a temporary rebuild plus, in WAL mode, a full copy in
// the -wal until TruncateWAL runs. Putting it in the hourly job would add that spike
// to every tick, including the ticks that pruned nothing, which is a worse
// operational property than the growth it cleans up.
//
// Ongoing growth does not require it: SQLite reuses freed pages for later
// inserts, so once the write-side dedup and a periodic prune hold the row count
// flat, the file stops growing on its own. VACUUM is only how you shrink it
// back down, once, after a backlog has already accumulated.
//
// In WAL mode VACUUM writes the rebuilt database into the -wal file, so the
// space it frees only reaches the filesystem after TruncateWAL. Kept separate so
// a checkpoint that cannot finish is reported without calling the (completed)
// rewrite a failure.
func (db *DB) Vacuum() error {
	if _, err := db.conn.Exec("VACUUM"); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	return nil
}

// TruncateWAL checkpoints the whole WAL into the database and resets the -wal
// file to zero bytes. After a VACUUM the WAL holds a full copy of the store: on
// the live store `repo prune --vacuum` left an 845 MB WAL beside an 837 MB file
// (#441).
//
// It reports false, with a nil error, when another process is reading or writing
// the store past busy_timeout: SQLite returns busy=1 as a result row, not an
// error. The space then comes back later rather than now: once nothing pins the
// WAL, an automatic checkpoint copies it back and the next commit trims it to
// journal_size_limit. The caller says so rather than claiming success.
func (db *DB) TruncateWAL() (bool, error) {
	var busy, logFrames, checkpointed int
	if err := db.conn.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return false, fmt.Errorf("wal checkpoint: %w", err)
	}
	return busy == 0, nil
}

func (db *DB) setPragmas() error {
	for _, p := range []string{
		// busy_timeout MUST come first: switching journal_mode to WAL (and WAL
		// recovery) can itself hit a transient lock when another process opens the
		// same store concurrently. Without busy_timeout already in effect, that
		// `PRAGMA journal_mode=WAL` fails immediately with "database is locked"
		// (SQLITE_BUSY_RECOVERY). Setting the timeout first lets every subsequent
		// PRAGMA — and the BEGIN IMMEDIATE that _txlock=immediate makes each
		// transaction use (see storeDSN + migrate()) — wait up to 5s instead of
		// erroring. MaxOpenConns(1) only serializes in-process; a second runecho
		// process (CLI write vs. MCP first-run migrate, or two guard hooks) still
		// contends for the write lock.
		"PRAGMA busy_timeout=5000",
		"PRAGMA journal_mode=WAL",
		"PRAGMA foreign_keys=ON",
		"PRAGMA synchronous=NORMAL",
		// Cap the -wal file's resting size. Without it the WAL never shrinks
		// below its high-water mark while any connection is open (runecho-mcp
		// holds one for a whole session), so one large prune or reindex leaves
		// that much disk behind indefinitely. SQLite trims the WAL to this limit
		// whenever it resets it after a checkpoint (#441).
		"PRAGMA journal_size_limit=67108864",
	} {
		if _, err := db.conn.Exec(p); err != nil {
			return fmt.Errorf("pragma %q: %w", p, err)
		}
	}
	return nil
}

// ErrSchemaNewer marks the permanent (non-transient) open failure where the
// store was migrated by a newer binary. Callers that degrade gracefully on
// open errors (the guard is fail-open by design) must still surface THIS one
// loudly: it means validation is silently disabled until the stale binary is
// rebuilt, and it never resolves on its own.
var ErrSchemaNewer = errors.New("store schema is newer than this binary")

// newerSchemaErr reports a store migrated by a newer binary than this one. Built
// in one place so the pre-lock read and the under-lock re-read in migrate() stay
// identical.
func newerSchemaErr(version int) error {
	return fmt.Errorf("db schema version %d is newer than this binary supports (%d); upgrade runecho: %w", version, len(migrations), ErrSchemaNewer)
}

// migration brings the schema from version N to N+1, where N is its index in the
// migrations slice. Each runs inside a single write-locked transaction that also
// bumps user_version, so a partial upgrade can never leave a torn schema and a
// concurrent opener can never re-run an already-applied step.
type migration func(*sql.Tx) error

var migrations = []migration{
	migrateV1,  // 0 → 1: baseline snapshots/files/symbols
	migrateV2,  // 1 → 2: central-store repos registry + snapshots.repo_id
	migrateV3,  // 2 → 3: split repo.Path into lookup key (path) + source root (source_root)
	migrateV4,  // 3 → 4: add common_dir — stable cross-worktree lookup key
	migrateV5,  // 4 → 5: add supported_seen — honest-coverage denominator
	migrateV6,  // 5 → 6: refs table — bare call sites per snapshot file
	migrateV7,  // 6 → 7: refs uniqueness — (file_id, name) enforced by the schema
	migrateV8,  // 7 → 8: symbols.sig_hash — per-symbol body hash for modified-symbol diff
	migrateV9,  // 8 → 9: contracts table — the active edit-scope binding per session
	migrateV10, // 9 → 10: symbols and refs stored once per distinct content
}

// Keyed by destination version: steps too long for whoever opens the store first.
var heavy = map[int]bool{10: true}

// SchemaVersion is the latest schema version this binary understands.
var SchemaVersion = len(migrations)

func (db *DB) version() (int, error) {
	var current int
	if err := db.conn.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	if current > len(migrations) {
		return 0, newerSchemaErr(current)
	}
	// A negative user_version can only come from a tampered or corrupt store;
	// without this guard it would index migrations[-1] below and panic every
	// opener (guard hook, MCP server, CLI) instead of failing with a message.
	if current < 0 {
		return 0, fmt.Errorf("invalid schema version %d (corrupt or tampered store)", current)
	}

	return current, nil
}

// SchemaCurrent reports whether the store still has the schema this binary
// supports. An open guarantees that, but another process can upgrade the store
// afterwards; for a store that got ahead the error wraps ErrSchemaNewer.
func (db *DB) SchemaCurrent() (bool, error) {
	current, err := db.version()
	return err == nil && current == len(migrations), err
}

func (db *DB) migrate(upgrading bool) error {
	current, err := db.version()
	if err != nil {
		return err
	}
	for current < len(migrations) {
		if !upgrading && heavy[current+1] {
			if err := checkHeavyStep(db.conn, db.path); err != nil {
				return err
			}
		}
		// Begin() emits BEGIN IMMEDIATE (the store DSN sets _txlock=immediate), so
		// the write lock is taken up front — waiting up to busy_timeout for a peer —
		// rather than lazily on first write. Two processes both at vN would
		// otherwise both read the stale version, both run the vN→vN+1 step, and
		// whichever lost the write-lock race would re-run e.g. `ALTER TABLE … ADD
		// COLUMN` on a schema that already has it: a hard "duplicate column" error
		// that fails Open (issue #107 F12).
		tx, err := db.conn.Begin()
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", current+1, err)
		}
		// Re-read the version under the write lock: a peer may have applied this
		// step while we waited for the lock. Resync to the current version and
		// re-evaluate (skipping already-applied steps) rather than blindly running
		// migrations[current]. Because we hold the write lock, `locked` is stable
		// for this iteration, so `current` only ever advances — the loop terminates.
		// (A `locked < current` downgrade can only come from corruption or a manual
		// PRAGMA edit; the ALTERs have no IF NOT EXISTS, so it fails Open loudly
		// rather than silently mis-migrating — an acceptable failure for a tampered
		// store.)
		var locked int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&locked); err != nil {
			tx.Rollback()
			return fmt.Errorf("read user_version under lock: %w", err)
		}
		if locked > len(migrations) {
			tx.Rollback()
			return newerSchemaErr(locked)
		}
		if locked != current {
			tx.Rollback()
			current = locked
			continue
		}
		// A writer could have inserted the first file between the fast check and BEGIN.
		if !upgrading && heavy[current+1] {
			if err := checkHeavyStep(tx, db.path); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := migrations[current](tx); err != nil {
			tx.Rollback()
			return fmt.Errorf("migrate to v%d: %w", current+1, err)
		}
		// PRAGMA user_version cannot be parameterized; current+1 is a trusted index.
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", current+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("set user_version %d: %w", current+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", current+1, err)
		}
		current++
	}
	return nil
}

func migrateV1(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS snapshots (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id  TEXT NOT NULL,
			label       TEXT NOT NULL,
			timestamp   TEXT NOT NULL,
			root        TEXT NOT NULL,
			root_hash   TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_snapshots_session ON snapshots(session_id)`,
		`CREATE INDEX IF NOT EXISTS idx_snapshots_label   ON snapshots(label)`,
		`CREATE INDEX IF NOT EXISTS idx_snapshots_ts      ON snapshots(timestamp DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_snapshots_root    ON snapshots(root)`,

		`CREATE TABLE IF NOT EXISTS files (
			id           INTEGER PRIMARY KEY AUTOINCREMENT,
			snapshot_id  INTEGER NOT NULL REFERENCES snapshots(id),
			path         TEXT NOT NULL,
			content_hash TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_files_snapshot ON files(snapshot_id)`,

		`CREATE TABLE IF NOT EXISTS symbols (
			id      INTEGER PRIMARY KEY AUTOINCREMENT,
			file_id INTEGER NOT NULL REFERENCES files(id),
			name    TEXT NOT NULL,
			kind    TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_symbols_file ON symbols(file_id)`,
		`CREATE INDEX IF NOT EXISTS idx_symbols_name ON symbols(name)`,
	}
	return execAll(tx, stmts)
}

// migrateV2 introduces the central-store repos registry. snapshots.repo_id is the
// stable identity spine: a repo keeps its id across path moves, and all reads scope
// by repo_id instead of the root path string. Existing rows get repo_id=NULL (the
// central store starts empty, so there are none in practice).
func migrateV2(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS repos (
			id           INTEGER PRIMARY KEY AUTOINCREMENT,
			name         TEXT NOT NULL UNIQUE,
			path         TEXT NOT NULL UNIQUE,
			file_cap     INTEGER NOT NULL DEFAULT 0,
			enrolled_at  TEXT NOT NULL,
			last_indexed TEXT,
			parse_errors INTEGER NOT NULL DEFAULT 0
		)`,
		`ALTER TABLE snapshots ADD COLUMN repo_id INTEGER REFERENCES repos(id)`,
		`CREATE INDEX IF NOT EXISTS idx_snapshots_repo ON snapshots(repo_id)`,
	}
	return execAll(tx, stmts)
}

// migrateV3 splits repo.Path into two roles: the lookup key (path, unchanged,
// UNIQUE) and the source root for IR generation (source_root). Existing rows get
// source_root = path. Newly enrolled repos may differ (bare-repo worktrees where
// the enrolled path is a worktree dir but indexing should walk a different root).
func migrateV3(tx *sql.Tx) error {
	stmts := []string{
		`ALTER TABLE repos ADD COLUMN source_root TEXT`,
		`UPDATE repos SET source_root = path WHERE source_root IS NULL`,
	}
	return execAll(tx, stmts)
}

// migrateV4 adds common_dir — the git-common-dir of an enrolled repo, a stable
// identity shared by every worktree of that repo (bare or not). Lookup keyed on
// it resolves bare-repo claudew worktrees in O(1) without the worktree-list
// fallback. Existing rows get NULL (the column is populated lazily on enroll or
// on the guard's first resolution; pre-V4 repos fall back to the compat shim
// until then). The DB layer never shells to git, so there is no in-migration
// backfill.
func migrateV4(tx *sql.Tx) error {
	stmts := []string{
		`ALTER TABLE repos ADD COLUMN common_dir TEXT`,
		`CREATE INDEX IF NOT EXISTS idx_repos_common_dir ON repos(common_dir)`,
	}
	return execAll(tx, stmts)
}

// migrateV5 adds supported_seen — how many supported-extension files the last
// (re)index walk encountered, including those beyond the file cap. Together with
// the latest snapshot's file count this yields coverage % (the denominator the
// generator previously never reported). Existing rows get 0 = "not yet measured";
// the next reindex populates it.
func migrateV5(tx *sql.Tx) error {
	stmts := []string{
		`ALTER TABLE repos ADD COLUMN supported_seen INTEGER NOT NULL DEFAULT 0`,
	}
	return execAll(tx, stmts)
}

// migrateV6 adds the refs table — the bare function-call targets each snapshot
// file contains (IR v2). Deliberately a separate table, NOT symbols.kind='ref':
// refs are derived usage facts, not declared structure. Folding them into
// symbols would silently widen the guard's known-symbol set (loaders read all
// kinds) and pollute structural diffs with usage noise. Pre-V6 snapshots simply
// have no refs rows — "who calls X" answers from post-V6 snapshots only.
func migrateV6(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS refs (
			id      INTEGER PRIMARY KEY AUTOINCREMENT,
			file_id INTEGER NOT NULL REFERENCES files(id),
			name    TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_refs_file ON refs(file_id)`,
		`CREATE INDEX IF NOT EXISTS idx_refs_name ON refs(name)`,
	}
	return execAll(tx, stmts)
}

// migrateV7 enforces refs uniqueness per (file_id, name) at the schema level.
// Extraction dedupes upstream, but a constraint fails loudly if that ever
// loosens instead of bloating silently. Any pre-existing duplicates (none
// expected) are removed first; the plain file_id index is dropped because the
// unique index's prefix covers it.
func migrateV7(tx *sql.Tx) error {
	stmts := []string{
		`DELETE FROM refs WHERE id NOT IN (SELECT MIN(id) FROM refs GROUP BY file_id, name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_refs_unique ON refs(file_id, name)`,
		`DROP INDEX IF EXISTS idx_refs_file`,
	}
	return execAll(tx, stmts)
}

// migrateV8 adds the per-symbol body hash. Existing rows get an empty sig_hash
// (the column default), which the diff treats as "no hash available" — those
// symbols fall back to add/remove only, never a false "modified". New snapshots
// written after this migration carry real hashes for AST-extracted symbols.
func migrateV8(tx *sql.Tx) error {
	stmts := []string{
		`ALTER TABLE symbols ADD COLUMN sig_hash TEXT NOT NULL DEFAULT ''`,
	}
	return execAll(tx, stmts)
}

func execAll(tx *sql.Tx, stmts []string) error {
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return fmt.Errorf("exec %q: %w", s, err)
		}
	}
	return nil
}

// HealthInfo summarizes store-wide health (self-observing guarantee).
type HealthInfo struct {
	SchemaVersion int    `json:"schema_version"`
	Integrity     string `json:"integrity"` // "ok" or the failure detail
	RepoCount     int    `json:"repo_count"`
}

// Health reports schema version, integrity (live quick_check), and repo count.
func (db *DB) Health() (HealthInfo, error) {
	var h HealthInfo
	if err := db.conn.QueryRow("PRAGMA user_version").Scan(&h.SchemaVersion); err != nil {
		return h, fmt.Errorf("read user_version: %w", err)
	}
	qc, err := db.quickCheck()
	if err != nil {
		return h, err
	}
	h.Integrity = qc
	if err := db.conn.QueryRow("SELECT COUNT(*) FROM repos").Scan(&h.RepoCount); err != nil {
		return h, fmt.Errorf("count repos: %w", err)
	}
	return h, nil
}

// CountSnapshots returns the number of snapshots stored for repoID.
func (db *DB) CountSnapshots(repoID int64) (int, error) {
	var n int
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM snapshots WHERE repo_id = ?`, repoID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count snapshots: %w", err)
	}
	return n, nil
}

// SymbolsForLatestSnapshot returns the set of symbol names recorded in the most
// recent snapshot for repoID. Returns an empty map (no error) when there are no
// snapshots yet.
func (db *DB) SymbolsForLatestSnapshot(repoID int64) (map[string]struct{}, error) {
	rows, err := db.conn.Query(`
		SELECT DISTINCT s.name
		FROM files f
		JOIN content_symbols s ON s.content_id = f.content_id
		WHERE f.snapshot_id = (
			SELECT id FROM snapshots WHERE repo_id = ? ORDER BY timestamp DESC, id DESC LIMIT 1
		)`, repoID)
	if err != nil {
		return nil, fmt.Errorf("symbols for latest snapshot: %w", err)
	}
	defer rows.Close()

	out := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan symbol: %w", err)
		}
		out[name] = struct{}{}
	}
	return out, rows.Err()
}

// Close closes the underlying connection.
func (db *DB) Close() error {
	return db.conn.Close()
}
