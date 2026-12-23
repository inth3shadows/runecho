package snapshot

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/inth3shadows/runecho/internal/ir"
)

// autoSnapshotLabel is the reserved label for the E6 rolling snapshot. It is
// owned exclusively by RollAutoSnapshot / deleteAutoSnapshotsTx, which replace
// or delete every snapshot carrying it. SaveSnapshot rejects it so a user
// `snapshot --label=auto` cannot plant a "manual" snapshot that the next
// auto-roll silently deletes (violating the "manual snapshots are never touched"
// invariant) or that masquerades as the guard's freshness baseline in the interim.
const autoSnapshotLabel = "auto"

// SaveSnapshot persists a full IR snapshot in a single transaction, scoped to
// repoID (the stable repo identity). Returns the new snapshot ID.
func (db *DB) SaveSnapshot(repoID int64, sessionID, label, root string, irData *ir.IR) (int64, error) {
	if label == autoSnapshotLabel {
		return 0, fmt.Errorf("label %q is reserved for the auto-fresh rolling snapshot", label)
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	id, err := writeSnapshotTx(tx, repoID, sessionID, label, root, irData)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return id, nil
}

// RollAutoSnapshot atomically replaces the repo's single rolling "auto" snapshot:
// it deletes any existing auto snapshots AND writes the new one in ONE
// transaction. The E6 PostToolUse hook fires once per edit and can run
// concurrently with another hook (parallel/overlapping edits); doing the
// delete+insert as separate transactions left a window where two hooks could
// interleave (A.del, B.del, A.ins, B.ins) and leave two auto snapshots. A single
// transaction closes that window — SQLite serializes the writes, so the invariant
// "at most one auto snapshot per repo" holds under concurrency. Manual snapshots
// are never touched. Returns the new snapshot ID.
//
// Only files that differ from the previous auto snapshot are rewritten (#580):
// rewriting every row took seconds on a large repo, longer than the hook has.
// The rest move to the new snapshot, which still gets a new ID, so a diff that
// already resolved the old one fails with ErrSnapshotGone rather than mixing
// two versions. The stored rows end up exactly as a full write would leave them.
func (db *DB) RollAutoSnapshot(repoID int64, sessionID, root string, irData *ir.IR) (int64, error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin roll tx: %w", err)
	}
	defer tx.Rollback()
	var prev int64
	err = tx.QueryRow(`SELECT id FROM snapshots WHERE repo_id = ? AND label = ? ORDER BY id DESC LIMIT 1`,
		repoID, autoSnapshotLabel).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("find auto snapshot: %w", err)
	}
	kept, err := matchingFilesTx(tx, prev, irData)
	if err != nil {
		return 0, err
	}
	id, err := insertSnapshotTx(tx, repoID, sessionID, autoSnapshotLabel, root, irData.RootHash)
	if err != nil {
		return 0, err
	}
	move, err := tx.Prepare(`UPDATE files SET snapshot_id = ? WHERE id = ?`)
	if err != nil {
		return 0, fmt.Errorf("prepare file move: %w", err)
	}
	defer move.Close()
	for path, fileID := range kept {
		if _, err := move.Exec(id, fileID); err != nil {
			return 0, fmt.Errorf("move unchanged file %q: %w", path, err)
		}
	}
	// Whatever was not moved is out of date and goes with its snapshot.
	if err := deleteSnapshotsTx(tx, `s.repo_id = ? AND s.label = ? AND s.id <> ?`, repoID, autoSnapshotLabel, id); err != nil {
		return 0, fmt.Errorf("delete previous auto snapshots for repo %d: %w", repoID, err)
	}
	if err := insertFilesTx(tx, id, irData, kept); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit roll: %w", err)
	}
	return id, nil
}

// matchingFilesTx returns path -> files.id for the files stored under snapshotID
// that are exactly what irData holds. Symbols and refs are compared as well as
// the content hash: two worktrees can hold the same file read by different
// RunEcho releases, and the store must follow the index it is given. They are
// read per file, so files whose hash already differs cost nothing.
func matchingFilesTx(tx *sql.Tx, snapshotID int64, irData *ir.IR) (map[string]int64, error) {
	kept := map[string]int64{}
	rows, err := tx.Query(`SELECT id, path, content_hash FROM files WHERE snapshot_id = ?`, snapshotID)
	if err != nil {
		return nil, fmt.Errorf("read stored files: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var path, hash string
		if err := rows.Scan(&id, &path, &hash); err != nil {
			return nil, fmt.Errorf("scan stored file: %w", err)
		}
		if file, ok := irData.Files[path]; ok && file.Hash == hash {
			kept[path] = id
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read stored files: %w", err)
	}

	symStmt, err := tx.Prepare(`SELECT name, kind, sig_hash FROM symbols WHERE file_id = ? ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("prepare symbol read: %w", err)
	}
	defer symStmt.Close()
	refStmt, err := tx.Prepare(`SELECT name FROM refs WHERE file_id = ? ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("prepare ref read: %w", err)
	}
	defer refStmt.Close()
	for path, id := range kept {
		file := irData.Files[path]
		same, err := rowsMatch(symStmt, id, 3, len(file.Symbols), func(i int, row []string) bool {
			s := file.Symbols[i]
			return row[0] == s.Name && row[1] == s.Kind && row[2] == s.Hash
		})
		if err == nil && same {
			same, err = rowsMatch(refStmt, id, 1, len(file.Refs), func(i int, row []string) bool {
				return row[0] == file.Refs[i]
			})
		}
		if err != nil {
			return nil, fmt.Errorf("compare stored file %q: %w", path, err)
		}
		if !same {
			delete(kept, path)
		}
	}
	return kept, nil
}

// rowsMatch reports whether stmt returns exactly n rows of cols text columns for
// id, each accepted by eq.
func rowsMatch(stmt *sql.Stmt, id int64, cols, n int, eq func(i int, row []string) bool) (bool, error) {
	rows, err := stmt.Query(id)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	row, dest := make([]string, cols), make([]any, cols)
	for i := range row {
		dest[i] = &row[i]
	}
	i := 0
	for ; rows.Next(); i++ {
		if err := rows.Scan(dest...); err != nil {
			return false, err
		}
		if i == n || !eq(i, row) {
			return false, nil
		}
	}
	return i == n, rows.Err()
}

// ReindexLabel is the label the reindex path (the hourly job and the
// post-commit/post-merge/post-checkout hooks) always writes with. It is the
// only high-volume label in the store, which is why it is the only one
// SaveReindexSnapshot and the prune path treat specially.
const ReindexLabel = "reindex"

// SaveReindexSnapshot persists a "reindex" snapshot, or — when irData.RootHash
// already matches the repo's newest "reindex" snapshot — advances that existing
// row's timestamp instead of writing a byte-identical copy of the whole
// files/symbols/refs tree. Returns the resulting snapshot ID and whether a full
// write happened (false = touched an existing row).
//
// Why this exists: the hourly `repo reindex --all` job wrote a fresh snapshot
// on every tick regardless of whether anything changed. Measured on a real
// store, 73% of snapshots were content-duplicates (5,098 rows / 1,390 distinct
// root hashes; one repo held 458 snapshots across 3 distinct hashes), which is
// what grew history.db to 1.4GB here and 4.5GB on another machine (#351).
//
// Why it TOUCHES rather than skips — this is the whole correctness argument:
// the guard's staleness check reads the newest snapshot's OWN timestamp
// (cmd/runecho-guard/main.go: `time.Since(snaps[0].Timestamp) > maxAge`), not
// repos.last_indexed. A bare skip would freeze that timestamp at the last real
// content change, so any repo that stopped changing would start emitting
// "IR is stale" advisories once past RUNECHO_GUARD_MAX_AGE (default 24h) —
// trading a disk-growth bug for a false-advisory bug. Advancing the timestamp
// leaves that read exactly as fresh as a full rewrite would have, which is
// sound precisely because the content is identical by construction.
//
// The read and the branch share one transaction, so a concurrent writer (the
// hourly job racing a git hook's `repo reindex .` on the same repo) cannot slip
// between the hash comparison and the write.
//
// This mirrors what the guard hook has always done on its own path
// (RollAutoSnapshot's caller skips the store entirely when
// generator.UpdateFile reports the root hash unchanged); the reindex path
// simply never inherited it.
func (db *DB) SaveReindexSnapshot(repoID int64, sessionID, root string, irData *ir.IR) (id int64, wrote bool, err error) {
	tx, err := db.conn.Begin()
	if err != nil {
		return 0, false, fmt.Errorf("begin reindex tx: %w", err)
	}
	defer tx.Rollback()

	var existingID int64
	var existingHash string
	err = tx.QueryRow(
		`SELECT id, root_hash FROM snapshots
		 WHERE repo_id = ? AND label = ?
		 ORDER BY timestamp DESC, id DESC
		 LIMIT 1`,
		repoID, ReindexLabel,
	).Scan(&existingID, &existingHash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// No prior reindex snapshot for this repo — always a full write.
	case err != nil:
		return 0, false, fmt.Errorf("read latest reindex snapshot: %w", err)
	case existingHash == irData.RootHash:
		ts := time.Now().UTC().Format(time.RFC3339)
		if _, err := tx.Exec(
			`UPDATE snapshots SET timestamp = ?, session_id = ? WHERE id = ?`,
			ts, sessionID, existingID,
		); err != nil {
			return 0, false, fmt.Errorf("touch snapshot %d: %w", existingID, err)
		}
		if err := tx.Commit(); err != nil {
			return 0, false, fmt.Errorf("commit touch: %w", err)
		}
		return existingID, false, nil
	}

	newID, err := writeSnapshotTx(tx, repoID, sessionID, ReindexLabel, root, irData)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("commit reindex snapshot: %w", err)
	}
	return newID, true, nil
}

// writeSnapshotTx inserts a full IR snapshot using the provided transaction and
// returns the new snapshot ID. SaveSnapshot and SaveReindexSnapshot share it.
// RollAutoSnapshot uses its two halves, to insert only the files that differ.
func writeSnapshotTx(tx *sql.Tx, repoID int64, sessionID, label, root string, irData *ir.IR) (int64, error) {
	id, err := insertSnapshotTx(tx, repoID, sessionID, label, root, irData.RootHash)
	if err != nil {
		return 0, err
	}
	if err := insertFilesTx(tx, id, irData, nil); err != nil {
		return 0, err
	}
	return id, nil
}

// insertSnapshotTx inserts one snapshots row, without files.
func insertSnapshotTx(tx *sql.Tx, repoID int64, sessionID, label, root, rootHash string) (int64, error) {
	ts := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.Exec(
		`INSERT INTO snapshots (repo_id, session_id, label, timestamp, root, root_hash) VALUES (?, ?, ?, ?, ?, ?)`,
		repoID, sessionID, label, ts, root, rootHash,
	)
	if err != nil {
		return 0, fmt.Errorf("insert snapshot: %w", err)
	}
	snapshotID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return snapshotID, nil
}

// insertFilesTx writes irData's files, with their symbols and refs, under
// snapshotID, leaving out the paths in skip.
func insertFilesTx(tx *sql.Tx, snapshotID int64, irData *ir.IR, skip map[string]int64) error {
	// Sort paths for determinism.
	paths := make([]string, 0, len(irData.Files))
	for p := range irData.Files {
		if _, ok := skip[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)

	// Prepare the per-row inserts once — thousands of rows go through these
	// per snapshot, and re-parsing the SQL per Exec is pure waste.
	fileStmt, err := tx.Prepare(`INSERT INTO files (snapshot_id, path, content_hash) VALUES (?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare file insert: %w", err)
	}
	defer fileStmt.Close()
	symStmt, err := tx.Prepare(`INSERT INTO symbols (file_id, name, kind, sig_hash) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare symbol insert: %w", err)
	}
	defer symStmt.Close()
	// OR IGNORE backstops the (file_id, name) unique index (schema V7); the
	// generator already dedupes per file.
	refStmt, err := tx.Prepare(`INSERT OR IGNORE INTO refs (file_id, name) VALUES (?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare ref insert: %w", err)
	}
	defer refStmt.Close()

	for _, path := range paths {
		file := irData.Files[path]
		fRes, err := fileStmt.Exec(snapshotID, path, file.Hash)
		if err != nil {
			return fmt.Errorf("insert file %q: %w", path, err)
		}
		fileID, err := fRes.LastInsertId()
		if err != nil {
			return fmt.Errorf("last insert id for file: %w", err)
		}

		// Insert symbols (functions, classes, exports, imports). sig_hash is the
		// per-symbol body hash (empty unless the parser produced one — only
		// AST-extracted functions/methods carry it today). FileIR.Symbols is the
		// canonical, pre-correlated set, so no kind:name lookup is needed.
		for _, sym := range file.Symbols {
			if _, err := symStmt.Exec(fileID, sym.Name, sym.Kind, sym.Hash); err != nil {
				return fmt.Errorf("insert symbol %q: %w", sym.Name, err)
			}
		}

		// Refs live in their own table (see migrateV6) so they never leak into
		// symbol loaders or structural diffs.
		for _, name := range file.Refs {
			if _, err := refStmt.Exec(fileID, name); err != nil {
				return fmt.Errorf("insert ref %q: %w", name, err)
			}
		}
	}

	return nil
}

// GetLatestByLabel returns the most recent snapshot for repoID with the given label.
// Returns nil, nil if no matching snapshot exists.
func (db *DB) GetLatestByLabel(repoID int64, label string) (*SnapshotMeta, error) {
	row := db.conn.QueryRow(
		`SELECT s.id, s.repo_id, s.session_id, s.label, s.timestamp, s.root, s.root_hash,
		        (SELECT COUNT(*) FROM files WHERE snapshot_id = s.id) AS file_count
		 FROM snapshots s
		 WHERE s.repo_id = ? AND s.label = ?
		 ORDER BY s.timestamp DESC, s.id DESC
		 LIMIT 1`,
		repoID, label,
	)
	return scanMeta(row)
}

// GetLatestByLabelSession returns the most recent snapshot for repoID with the
// given label AND session id. Returns nil, nil if no matching snapshot exists.
// Used by `diff --since=<label> --session=<id>` (CLI and MCP) to pin the
// reference point to a specific session instead of whatever session most
// recently used the label.
func (db *DB) GetLatestByLabelSession(repoID int64, label, sessionID string) (*SnapshotMeta, error) {
	row := db.conn.QueryRow(
		`SELECT s.id, s.repo_id, s.session_id, s.label, s.timestamp, s.root, s.root_hash,
		        (SELECT COUNT(*) FROM files WHERE snapshot_id = s.id) AS file_count
		 FROM snapshots s
		 WHERE s.repo_id = ? AND s.label = ? AND s.session_id = ?
		 ORDER BY s.timestamp DESC, s.id DESC
		 LIMIT 1`,
		repoID, label, sessionID,
	)
	return scanMeta(row)
}

// RefsToName returns the sorted file paths in snapshot snapshotID whose indexed
// refs include name — "who calls X" as of that snapshot. Empty for pre-V6
// snapshots (no refs rows were stored). The answer is deterministic: it derives
// from the stored IR, not from any live scan.
func (db *DB) RefsToName(snapshotID int64, name string) ([]string, error) {
	// No DISTINCT needed: (file_id, name) is unique by schema (V7).
	rows, err := db.conn.Query(
		`SELECT f.path FROM refs r
		 JOIN files f ON r.file_id = f.id
		 WHERE f.snapshot_id = ? AND r.name = ?
		 ORDER BY f.path`,
		snapshotID, name,
	)
	if err != nil {
		return nil, fmt.Errorf("refs to %q: %w", name, err)
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}

// DefsOfName returns the sorted, de-duplicated file paths in snapshot
// snapshotID whose indexed symbols include a definition named name — "who
// else defines X" as of that snapshot. The mirror of RefsToName ("who calls
// X"), against the symbols table instead of refs.
//
// kind IN ('function','class') — narrower than "not import" — is deliberate,
// not just import-exclusion: an "export" row can be a genuine value binding
// (`export const Foo = 1`) OR a pure re-export pass-through with no local
// definition at all (`export { Foo } from './other'`; internal/parser/js.go's
// exportNamedRegex stores both identically under kind="export", a known
// parser limitation — see js_precision_test.go's reexport_from_module_named
// case). There is no way to tell those apart from the Symbol alone, so
// "export" can't be trusted as evidence of a definition here. function/class
// both still catch every "did someone reimplement X" case this exists for
// (exported TS interface/type/enum lands in class too — see RefsToName's
// sibling comment) without the re-export false-positive; the cost is losing
// duplicate-detection for plain exported const/var/const-only names (Go's
// top-level const/var, JS/TS non-function exports), which is an accepted,
// lower-value trade — those recur legitimately across files far more often
// than functions/types do.
//
// DISTINCT is required here (unlike RefsToName, which relies on the V7
// (file_id,name) unique index on refs): symbols carries no such uniqueness —
// a single file can have two rows for the same name under different kinds
// (an exported TS interface/type/enum lands in both "class" and "export", see
// internal/parser/js.go), so an unfiltered join would double-count that file.
func (db *DB) DefsOfName(snapshotID int64, name string) ([]string, error) {
	rows, err := db.conn.Query(
		`SELECT DISTINCT f.path FROM symbols s
		 JOIN files f ON s.file_id = f.id
		 WHERE f.snapshot_id = ? AND s.name = ? AND s.kind IN ('function', 'class')
		 ORDER BY f.path`,
		snapshotID, name,
	)
	if err != nil {
		return nil, fmt.Errorf("defs of %q: %w", name, err)
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}

// GetByID returns a snapshot by its primary key.
func (db *DB) GetByID(id int64) (*SnapshotMeta, error) {
	row := db.conn.QueryRow(
		`SELECT s.id, s.repo_id, s.session_id, s.label, s.timestamp, s.root, s.root_hash,
		        (SELECT COUNT(*) FROM files WHERE snapshot_id = s.id) AS file_count
		 FROM snapshots s
		 WHERE s.id = ?`,
		id,
	)
	return scanMeta(row)
}

// List returns the n most recent snapshots for repoID (all labels).
func (db *DB) List(repoID int64, n int) ([]SnapshotMeta, error) {
	rows, err := db.conn.Query(
		`SELECT s.id, s.repo_id, s.session_id, s.label, s.timestamp, s.root, s.root_hash,
		        (SELECT COUNT(*) FROM files WHERE snapshot_id = s.id) AS file_count
		 FROM snapshots s
		 WHERE s.repo_id = ?
		 ORDER BY s.timestamp DESC, s.id DESC
		 LIMIT ?`,
		repoID, n,
	)
	if err != nil {
		return nil, fmt.Errorf("list snapshots: %w", err)
	}
	defer rows.Close()

	var metas []SnapshotMeta
	for rows.Next() {
		m, err := scanMetaRow(rows)
		if err != nil {
			return nil, err
		}
		metas = append(metas, *m)
	}
	return metas, rows.Err()
}

// loadFilesBySnapshot returns path→content_hash for all files in a snapshot.
func (db *DB) loadFilesBySnapshot(snapshotID int64) (map[string]string, error) {
	rows, err := db.conn.Query(
		`SELECT path, content_hash FROM files WHERE snapshot_id = ?`, snapshotID,
	)
	if err != nil {
		return nil, fmt.Errorf("load files: %w", err)
	}
	defer rows.Close()

	m := make(map[string]string)
	for rows.Next() {
		var path, hash string
		if err := rows.Scan(&path, &hash); err != nil {
			return nil, err
		}
		m[path] = hash
	}
	return m, rows.Err()
}

// loadSymbolsBySnapshot returns path→[]SymbolDelta for all symbols in a
// snapshot. computeDiff drops the internal kinds from both sides.
func (db *DB) loadSymbolsBySnapshot(snapshotID int64) (map[string][]SymbolDelta, error) {
	rows, err := db.conn.Query(
		`SELECT f.path, s.name, s.kind, s.sig_hash
		 FROM symbols s
		 JOIN files f ON f.id = s.file_id
		 WHERE f.snapshot_id = ?
		 ORDER BY f.path, s.kind, s.name`,
		snapshotID,
	)
	if err != nil {
		return nil, fmt.Errorf("load symbols: %w", err)
	}
	defer rows.Close()

	m := make(map[string][]SymbolDelta)
	for rows.Next() {
		var path, name, kind, sigHash string
		if err := rows.Scan(&path, &name, &kind, &sigHash); err != nil {
			return nil, err
		}
		m[path] = append(m[path], SymbolDelta{Name: name, Kind: kind, Hash: sigHash})
	}
	return m, rows.Err()
}

// scanMeta scans a single *sql.Row into a SnapshotMeta.
func scanMeta(row *sql.Row) (*SnapshotMeta, error) {
	m, err := scanMetaCols(row.Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan snapshot: %w", err)
	}
	return m, nil
}

// scanMetaRow scans a *sql.Rows row into a SnapshotMeta.
func scanMetaRow(rows *sql.Rows) (*SnapshotMeta, error) {
	m, err := scanMetaCols(rows.Scan)
	if err != nil {
		return nil, fmt.Errorf("scan snapshot row: %w", err)
	}
	return m, nil
}

// scanMetaCols scans the standard snapshot column order (id, repo_id, session_id,
// label, timestamp, root, root_hash, file_count) via the given Scan closure.
// repo_id is nullable for legacy (pre-central-store) rows.
func scanMetaCols(scan func(...any) error) (*SnapshotMeta, error) {
	var m SnapshotMeta
	var tsStr string
	var repoID sql.NullInt64
	if err := scan(&m.ID, &repoID, &m.SessionID, &m.Label, &tsStr, &m.Root, &m.RootHash, &m.FileCount); err != nil {
		return nil, err
	}
	m.RepoID = repoID.Int64
	var parseErr error
	m.Timestamp, parseErr = time.Parse(time.RFC3339, tsStr)
	if parseErr != nil {
		// Same posture as scanRepoCols: a malformed timestamp degrades to the
		// zero time but must not do so silently.
		fmt.Fprintf(os.Stderr, "runecho: warning: snapshot %d timestamp %q: %v\n", m.ID, tsStr, parseErr)
	}
	return &m, nil
}
