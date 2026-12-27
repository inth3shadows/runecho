package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/inth3shadows/runecho/internal/ir"
)

// Schema V10 stores what the parser read from a file once, however many
// snapshots and repos hold that file (#441). A files row says where: snapshot,
// path and content hash. A contents row, found by digest, says what: the
// symbols and refs, in order.
//
// The digest covers what is stored, not the file's text: files.content_hash
// cannot be the key, because two parser versions read different symbols from
// the same text.

type contentDigest [sha256.Size]byte

// digestContent hashes symbols and refs in order. Every string is preceded by
// its length and each list by its count, so no two contents share an encoding.
// The migration, the writers and VerifyContents must all use it: a second
// encoding would store everything again under other digests.
func digestContent(symbols []ir.Symbol, refs []string) contentDigest {
	var buf []byte
	str := func(s string) {
		buf = binary.AppendUvarint(buf, uint64(len(s)))
		buf = append(buf, s...)
	}
	buf = binary.AppendUvarint(buf, uint64(len(symbols)))
	for _, s := range symbols {
		str(s.Name)
		str(s.Kind)
		str(s.Hash)
	}
	buf = binary.AppendUvarint(buf, uint64(len(refs)))
	for _, r := range refs {
		str(r)
	}
	return sha256.Sum256(buf)
}

// uniqueRefs drops repeated names, which the schema does not hold. The generator
// already does, so this normally returns refs itself.
func uniqueRefs(refs []string) []string {
	seen := make(map[string]struct{}, len(refs))
	for i, r := range refs {
		if _, dup := seen[r]; !dup {
			seen[r] = struct{}{}
			continue
		}
		out := append([]string(nil), refs[:i]...)
		for _, r := range refs[i:] {
			if _, dup := seen[r]; !dup {
				seen[r] = struct{}{}
				out = append(out, r)
			}
		}
		return out
	}
	return refs
}

// contentWriter finds or inserts contents rows within one transaction.
type contentWriter struct {
	find, content, symbol, ref *sql.Stmt
}

func newContentWriter(tx *sql.Tx) (*contentWriter, error) {
	w := &contentWriter{}
	for _, p := range []struct {
		stmt  **sql.Stmt
		query string
	}{
		{&w.find, `SELECT id FROM contents WHERE digest = ?`},
		{&w.content, `INSERT INTO contents (digest, symbol_count, ref_count) VALUES (?, ?, ?)`},
		{&w.symbol, `INSERT INTO content_symbols (content_id, name, kind, sig_hash) VALUES (?, ?, ?, ?)`},
		{&w.ref, `INSERT INTO content_refs (content_id, name) VALUES (?, ?)`},
	} {
		stmt, err := tx.Prepare(p.query)
		if err != nil {
			w.Close()
			return nil, fmt.Errorf("prepare %q: %w", p.query, err)
		}
		*p.stmt = stmt
	}
	return w, nil
}

func (w *contentWriter) Close() {
	for _, s := range []*sql.Stmt{w.find, w.content, w.symbol, w.ref} {
		if s != nil {
			s.Close()
		}
	}
}

// id returns the contents row that holds exactly these symbols and refs.
func (w *contentWriter) id(symbols []ir.Symbol, refs []string) (int64, error) {
	refs = uniqueRefs(refs)
	digest := digestContent(symbols, refs)
	var id int64
	err := w.find.QueryRow(digest[:]).Scan(&id)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	return w.insert(digest, symbols, refs)
}

func (w *contentWriter) insert(digest contentDigest, symbols []ir.Symbol, refs []string) (int64, error) {
	res, err := w.content.Exec(digest[:], len(symbols), len(refs))
	if err != nil {
		return 0, fmt.Errorf("insert content: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id for content: %w", err)
	}
	for _, s := range symbols {
		if _, err := w.symbol.Exec(id, s.Name, s.Kind, s.Hash); err != nil {
			return 0, fmt.Errorf("insert symbol %q: %w", s.Name, err)
		}
	}
	for _, r := range refs {
		if _, err := w.ref.Exec(id, r); err != nil {
			return 0, fmt.Errorf("insert ref %q: %w", r, err)
		}
	}
	return id, nil
}

// migrateV10 moves symbols and refs from one copy per snapshot to one copy per
// distinct content. It is heavy: 44 s on a 1 GB store.
//
// files gains a column instead of being rebuilt, because dropping a table that
// others reference is the trap described at deleteSnapshotsTx. Nothing
// references symbols and refs, so dropping those two is safe.
func migrateV10(tx *sql.Tx) error {
	if err := execAll(tx, []string{
		// AUTOINCREMENT: if a row is ever lost, its id must not go to another
		// content, because the files that still point at it would show that one.
		`CREATE TABLE contents (
			id           INTEGER PRIMARY KEY AUTOINCREMENT,
			digest       BLOB NOT NULL UNIQUE,
			symbol_count INTEGER NOT NULL,
			ref_count    INTEGER NOT NULL
		)`,
		// Explicit ids: they keep the order of a file's symbols, and VACUUM may
		// renumber implicit ones.
		`CREATE TABLE content_symbols (
			id         INTEGER PRIMARY KEY,
			content_id INTEGER NOT NULL REFERENCES contents(id),
			name       TEXT NOT NULL,
			kind       TEXT NOT NULL,
			sig_hash   TEXT NOT NULL
		)`,
		`CREATE TABLE content_refs (
			id         INTEGER PRIMARY KEY,
			content_id INTEGER NOT NULL REFERENCES contents(id),
			name       TEXT NOT NULL
		)`,
		`ALTER TABLE files ADD COLUMN content_id INTEGER REFERENCES contents(id)`,
	}); err != nil {
		return err
	}
	if err := fillContents(tx); err != nil {
		return err
	}
	if err := execAll(tx, []string{
		`DROP TABLE refs`,
		`DROP TABLE symbols`,
		`CREATE INDEX idx_content_symbols_content ON content_symbols(content_id)`,
		`CREATE INDEX idx_content_symbols_name    ON content_symbols(name)`,
		`CREATE UNIQUE INDEX idx_content_refs_unique ON content_refs(content_id, name)`,
		`CREATE INDEX idx_content_refs_name       ON content_refs(name)`,
		// Both columns: a lookup by name goes content -> file of one snapshot.
		`CREATE INDEX idx_files_content ON files(content_id, snapshot_id)`,
		// SQLite cannot add NOT NULL to a filled table, and no foreign key objects
		// to a NULL. Such a file would silently have no symbols.
		`CREATE TRIGGER files_need_content BEFORE INSERT ON files
		 WHEN NEW.content_id IS NULL
		 BEGIN SELECT RAISE(ABORT, 'files row without content_id'); END`,
	}); err != nil {
		return err
	}
	return nil
}

// fillContents reads the V9 rows file by file and sets every files.content_id.
func fillContents(tx *sql.Tx) error {
	fileIDs, err := queryIDs(tx, `SELECT id FROM files ORDER BY id`)
	if err != nil {
		return err
	}
	w, err := newContentWriter(tx)
	if err != nil {
		return err
	}
	defer w.Close()

	// Three cursors in step, all in files.id order. The indexes on file_id give
	// that order, with a file's own rows in the order they were written.
	symbols, err := openGroups(tx, `SELECT file_id, name, kind, sig_hash FROM symbols ORDER BY file_id, id`, 3)
	if err != nil {
		return err
	}
	defer symbols.Close()
	refs, err := openGroups(tx, `SELECT file_id, name FROM refs ORDER BY file_id, id`, 1)
	if err != nil {
		return err
	}
	defer refs.Close()

	known := map[contentDigest]int64{}
	contentOf := make([]int64, len(fileIDs))
	for i, fileID := range fileIDs {
		syms, names, err := nextContent(symbols, refs, fileID)
		if err != nil {
			return err
		}
		digest := digestContent(syms, names)
		id, ok := known[digest]
		if !ok {
			if id, err = w.insert(digest, syms, names); err != nil {
				return err
			}
			known[digest] = id
		}
		contentOf[i] = id
	}
	symbols.Close()
	refs.Close()

	set, err := tx.Prepare(`UPDATE files SET content_id = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare content_id: %w", err)
	}
	defer set.Close()
	for i, fileID := range fileIDs {
		if _, err := set.Exec(contentOf[i], fileID); err != nil {
			return fmt.Errorf("set content_id of file %d: %w", fileID, err)
		}
	}
	return checkFill(tx)
}

// checkFill compares the new tables with the old ones while both exist. The old
// rows are gone after this, so any difference stops the migration.
func checkFill(tx *sql.Tx) error {
	for _, c := range []struct{ what, old, now string }{
		{"files", `SELECT COUNT(*) FROM files`, `SELECT COUNT(*) FROM files f JOIN contents c ON c.id = f.content_id`},
		{"symbols",
			`SELECT COUNT(*) FROM symbols WHERE file_id IN (SELECT id FROM files)`,
			`SELECT COALESCE(SUM(c.symbol_count), 0) FROM files f JOIN contents c ON c.id = f.content_id`},
		{"refs",
			`SELECT COUNT(*) FROM refs WHERE file_id IN (SELECT id FROM files)`,
			`SELECT COALESCE(SUM(c.ref_count), 0) FROM files f JOIN contents c ON c.id = f.content_id`},
		{"stored symbols", `SELECT COALESCE(SUM(symbol_count), 0) FROM contents`, `SELECT COUNT(*) FROM content_symbols`},
		{"stored refs", `SELECT COALESCE(SUM(ref_count), 0) FROM contents`, `SELECT COUNT(*) FROM content_refs`},
	} {
		var old, now int64
		if err := tx.QueryRow(c.old).Scan(&old); err != nil {
			return fmt.Errorf("count %s: %w", c.what, err)
		}
		if err := tx.QueryRow(c.now).Scan(&now); err != nil {
			return fmt.Errorf("count %s: %w", c.what, err)
		}
		if old != now {
			return fmt.Errorf("%s do not add up: %d before, %d after", c.what, old, now)
		}
	}
	return nil
}

func queryIDs(tx *sql.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("read ids: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// groups reads rows of (owner id, text columns...) sorted by owner, one owner
// at a time.
type groups struct {
	rows  *sql.Rows
	owner int64
	row   []string
	dest  []any
	more  bool
}

func openGroups(tx *sql.Tx, query string, cols int) (*groups, error) {
	rows, err := tx.Query(query)
	if err != nil {
		return nil, fmt.Errorf("query %q: %w", query, err)
	}
	g := &groups{rows: rows, row: make([]string, cols)}
	g.dest = append(g.dest, &g.owner)
	for i := range g.row {
		g.dest = append(g.dest, &g.row[i])
	}
	if err := g.step(); err != nil {
		rows.Close()
		return nil, err
	}
	return g, nil
}

func (g *groups) step() error {
	if g.more = g.rows.Next(); !g.more {
		return g.rows.Err()
	}
	return g.rows.Scan(g.dest...)
}

// next returns owner's rows. Rows of an owner nobody asked for are skipped:
// nothing could read them.
func (g *groups) next(owner int64) (out [][]string, err error) {
	for g.more && g.owner <= owner {
		if g.owner == owner {
			out = append(out, append([]string(nil), g.row...))
		}
		if err := g.step(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// nextContent returns the symbols and refs of one owner.
func nextContent(symbols, refs *groups, owner int64) ([]ir.Symbol, []string, error) {
	symRows, err := symbols.next(owner)
	if err != nil {
		return nil, nil, fmt.Errorf("read symbols: %w", err)
	}
	refRows, err := refs.next(owner)
	if err != nil {
		return nil, nil, fmt.Errorf("read refs: %w", err)
	}
	syms := make([]ir.Symbol, len(symRows))
	for i, r := range symRows {
		syms[i] = ir.Symbol{Name: r[0], Kind: r[1], Hash: r[2]}
	}
	names := make([]string, len(refRows))
	for i, r := range refRows {
		names[i] = r[0]
	}
	return syms, names, nil
}

func (g *groups) Close() { g.rows.Close() }

// deleteUnusedContentsTx deletes the contents listed in temp.unused_contents
// that no files row points at. All three statements use the same list, so if it
// were ever wrong, the foreign key on files.content_id refuses the last one and
// the whole transaction rolls back.
func deleteUnusedContentsTx(tx *sql.Tx) error {
	return execAll(tx, []string{
		`DELETE FROM temp.unused_contents WHERE EXISTS (SELECT 1 FROM files f WHERE f.content_id = unused_contents.id)`,
		`DELETE FROM content_refs    WHERE content_id IN (SELECT id FROM temp.unused_contents)`,
		`DELETE FROM content_symbols WHERE content_id IN (SELECT id FROM temp.unused_contents)`,
		`DELETE FROM contents        WHERE id         IN (SELECT id FROM temp.unused_contents)`,
	})
}

// ContentReport is what VerifyContents found. Damage here is worse than in a
// table with one copy per snapshot: later snapshots reuse a row by its digest,
// so reindexing does not heal it.
type ContentReport struct {
	Contents   int     // rows checked
	Damaged    []int64 // rows whose symbols and refs do not give their digest
	LostFiles  int     // files whose contents row is gone
	Snapshots  int     // snapshots with a damaged row or a lost file
	Miscounted []int64 // rows that are sound but for a stored count
	Stray      int     // symbols and refs of no contents row, and files of no snapshot
	Unused     int     // rows no file points at: wasted space
}

// Sound reports whether there is nothing to repair.
func (r ContentReport) Sound() bool {
	return len(r.Damaged) == 0 && r.LostFiles == 0 && len(r.Miscounted) == 0 && r.Stray == 0 && r.Unused == 0
}

const (
	lostFiles    = `FROM files WHERE (content_id IS NULL OR content_id NOT IN (SELECT id FROM contents))`
	strayFiles   = `FROM files WHERE snapshot_id NOT IN (SELECT id FROM snapshots)`
	straySymbols = `FROM content_symbols WHERE content_id NOT IN (SELECT id FROM contents)`
	strayRefs    = `FROM content_refs    WHERE content_id NOT IN (SELECT id FROM contents)`
	unused       = `FROM contents WHERE NOT EXISTS (SELECT 1 FROM files f WHERE f.content_id = contents.id)`
)

// VerifyContents recomputes every digest. It only reads, so others can write
// meanwhile.
func (db *DB) VerifyContents() (ContentReport, error) {
	tx, err := db.conn.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ContentReport{}, fmt.Errorf("begin verify: %w", err)
	}
	defer tx.Rollback()
	return verifyContentsTx(tx, "")
}

// verifyContentsTx checks every contents row, or those with an id in the table
// only. The rest of the report always covers the whole store. It leaves the
// snapshots to delete in temp.damaged_snapshots.
func verifyContentsTx(tx *sql.Tx, only string) (r ContentReport, err error) {
	in := func(column string) string {
		if only == "" {
			return ""
		}
		return ` WHERE ` + column + ` IN (SELECT id FROM ` + only + `)`
	}
	if err := execAll(tx, []string{
		`CREATE TEMP TABLE IF NOT EXISTS damaged_snapshots (id INTEGER PRIMARY KEY)`,
		`DELETE FROM temp.damaged_snapshots`,
	}); err != nil {
		return r, err
	}
	rows, err := tx.Query(`SELECT id, digest, symbol_count, ref_count FROM contents` + in("id") + ` ORDER BY id`)
	if err != nil {
		return r, fmt.Errorf("read contents: %w", err)
	}
	defer rows.Close()
	symbols, err := openGroups(tx, `SELECT content_id, name, kind, sig_hash FROM content_symbols`+in("content_id")+` ORDER BY content_id, id`, 3)
	if err != nil {
		return r, err
	}
	defer symbols.Close()
	refs, err := openGroups(tx, `SELECT content_id, name FROM content_refs`+in("content_id")+` ORDER BY content_id, id`, 1)
	if err != nil {
		return r, err
	}
	defer refs.Close()
	for rows.Next() {
		var id int64
		var digest []byte
		var symbolCount, refCount int
		if err := rows.Scan(&id, &digest, &symbolCount, &refCount); err != nil {
			return r, fmt.Errorf("scan content: %w", err)
		}
		syms, names, err := nextContent(symbols, refs, id)
		if err != nil {
			return r, err
		}
		if want := digestContent(syms, names); !bytes.Equal(want[:], digest) {
			r.Damaged = append(r.Damaged, id)
		} else if len(syms) != symbolCount || len(names) != refCount {
			r.Miscounted = append(r.Miscounted, id)
		}
		r.Contents++
	}
	if err := rows.Err(); err != nil {
		return r, fmt.Errorf("read contents: %w", err)
	}
	rows.Close()
	symbols.Close()
	refs.Close()

	for _, id := range r.Damaged {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO temp.damaged_snapshots SELECT snapshot_id FROM files WHERE content_id = ? AND snapshot_id IN (SELECT id FROM snapshots)`, id); err != nil {
			return r, fmt.Errorf("list damaged snapshots: %w", err)
		}
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO temp.damaged_snapshots SELECT snapshot_id ` + lostFiles + ` AND snapshot_id IN (SELECT id FROM snapshots)`); err != nil {
		return r, fmt.Errorf("list damaged snapshots: %w", err)
	}
	err = tx.QueryRow(`SELECT (SELECT COUNT(*) FROM temp.damaged_snapshots), (SELECT COUNT(*) `+lostFiles+`),
		(SELECT COUNT(*) `+strayFiles+`) + (SELECT COUNT(*) `+straySymbols+`) + (SELECT COUNT(*) `+strayRefs+`), (SELECT COUNT(*) `+unused+`)`).
		Scan(&r.Snapshots, &r.LostFiles, &r.Stray, &r.Unused)
	if err != nil {
		return r, fmt.Errorf("count damage: %w", err)
	}
	return r, nil
}

// RepairContents deletes the snapshots with damaged or missing contents, so that
// the next reindex stores them again, and rows that nothing uses. A wrong count
// is corrected in place. The report says what it found.
//
// The long scan runs first, without the write lock. Only the rows it lists are
// checked again under the lock, so damage done in between can remain for the
// next run.
func (db *DB) RepairContents() (ContentReport, error) {
	found, err := db.VerifyContents()
	if err != nil || found.Sound() {
		return found, err
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return ContentReport{}, fmt.Errorf("begin repair: %w", err)
	}
	defer tx.Rollback()
	if err := execAll(tx, []string{
		`CREATE TEMP TABLE IF NOT EXISTS suspect_contents (id INTEGER PRIMARY KEY)`,
		`DELETE FROM temp.suspect_contents`,
	}); err != nil {
		return ContentReport{}, err
	}
	for _, id := range slices.Concat(found.Damaged, found.Miscounted) {
		if _, err := tx.Exec(`INSERT INTO temp.suspect_contents VALUES (?)`, id); err != nil {
			return ContentReport{}, fmt.Errorf("list suspect content: %w", err)
		}
	}
	r, err := verifyContentsTx(tx, "temp.suspect_contents")
	if err != nil {
		return r, err
	}
	r.Contents = found.Contents
	if err := deleteSnapshotsTx(tx, `s.id IN (SELECT id FROM temp.damaged_snapshots)`); err != nil {
		return r, fmt.Errorf("delete damaged snapshots: %w", err)
	}
	if err := execAll(tx, []string{
		`DELETE ` + strayFiles, // first: they keep contents in use
		`DELETE ` + straySymbols,
		`DELETE ` + strayRefs,
		`DELETE FROM temp.unused_contents`,
		`INSERT INTO temp.unused_contents SELECT id ` + unused,
	}); err != nil {
		return r, err
	}
	if err := deleteUnusedContentsTx(tx); err != nil {
		return r, err
	}
	for _, id := range r.Miscounted {
		if _, err := tx.Exec(`UPDATE contents SET
			symbol_count = (SELECT COUNT(*) FROM content_symbols WHERE content_id = contents.id),
			ref_count    = (SELECT COUNT(*) FROM content_refs    WHERE content_id = contents.id) WHERE id = ?`, id); err != nil {
			return r, fmt.Errorf("correct the counts of content %d: %w", id, err)
		}
	}
	return r, tx.Commit()
}

// DamagedContents counts contents rows whose stored counts do not match their
// symbols and refs, and files without a contents row. It is the cheap part of
// VerifyContents, for doctor.
func (db *DB) DamagedContents() (int, error) {
	var n int
	err := db.conn.QueryRow(`SELECT (SELECT COUNT(*) ` + lostFiles + `) + (SELECT COUNT(*) FROM contents c
		WHERE symbol_count <> (SELECT COUNT(*) FROM content_symbols s WHERE s.content_id = c.id)
		   OR ref_count    <> (SELECT COUNT(*) FROM content_refs r WHERE r.content_id = c.id))`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("compare content counts: %w", err)
	}
	return n, nil
}
