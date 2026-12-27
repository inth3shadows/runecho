package snapshot

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/inth3shadows/runecho/internal/ir"
)

// saveV9 writes one snapshot the way V9 did: a copy of every symbol and ref.
func saveV9(t *testing.T, conn *sql.DB, repo int64, label string, files map[string]ir.FileIR) int64 {
	t.Helper()
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) int64 {
		t.Helper()
		res, err := tx.Exec(query, args...)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	sid := exec(`INSERT INTO snapshots (repo_id, session_id, label, timestamp, root, root_hash) VALUES (?, '', ?, '2026-01-01T00:00:00Z', '/r', 'h')`, repo, label)
	for _, p := range slices.Sorted(maps.Keys(files)) {
		f := files[p]
		fid := exec(`INSERT INTO files (snapshot_id, path, content_hash) VALUES (?, ?, ?)`, sid, p, f.Hash)
		for _, s := range f.Symbols {
			exec(`INSERT INTO symbols (file_id, name, kind, sig_hash) VALUES (?, ?, ?, ?)`, fid, s.Name, s.Kind, s.Hash)
		}
		for _, r := range f.Refs {
			exec(`INSERT INTO refs (file_id, name) VALUES (?, ?)`, fid, r)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return sid
}

// v9Store builds a V9 store with 3 repos and 12 snapshots of overlapping files,
// and returns what each snapshot holds.
func v9Store(t *testing.T) (path string, want map[int64]map[string]ir.FileIR) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "history.db")
	buildStoreAtVersion(t, path, 9)
	conn, err := sql.Open("sqlite", storeDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := rand.New(rand.NewSource(441))
	file := func() ir.FileIR {
		f := ir.FileIR{Hash: fmt.Sprint(r.Intn(1000))}
		for i := r.Intn(5); i > 0; i-- { // repeats and any order, so order is tested
			f.Symbols = append(f.Symbols, ir.Symbol{Name: fmt.Sprintf("S%d", r.Intn(4)), Kind: []string{"function", "class"}[r.Intn(2)], Hash: []string{"", "x"}[r.Intn(2)]})
		}
		for _, i := range r.Perm(4)[:r.Intn(4)] {
			f.Refs = append(f.Refs, fmt.Sprintf("R%d", i))
		}
		return f
	}
	want = map[int64]map[string]ir.FileIR{}
	for repo := int64(1); repo <= 3; repo++ {
		if _, err := conn.Exec(`INSERT INTO repos (id, name, path, enrolled_at) VALUES (?, ?, ?, '2026-01-01T00:00:00Z')`, repo, fmt.Sprint("r", repo), fmt.Sprint("/r", repo)); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]ir.FileIR{}
	for i := 0; i < 12; i++ {
		for j := 0; j < 4; j++ {
			files[fmt.Sprintf("f%d.go", r.Intn(10))] = file()
		}
		label := ReindexLabel
		if i >= 9 {
			label = autoSnapshotLabel
		}
		want[saveV9(t, conn, int64(i%3+1), label, files)] = maps.Clone(files)
	}
	return path, want
}

func contentCount(t *testing.T, db *DB) (n int) {
	t.Helper()
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM contents`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func checkSnapshots(t *testing.T, db *DB, want map[int64]map[string]ir.FileIR, when string) {
	t.Helper()
	for id, files := range want {
		if got := storedFiles(t, db, id); !sameFiles(got, files) {
			t.Errorf("%s: snapshot %d = %v, want %v", when, id, got, files)
		}
	}
}

// The upgrade keeps every snapshot exactly, in order, and stores each distinct
// content once.
func TestMigrateV10KeepsEverySnapshot(t *testing.T) {
	path, want := v9Store(t)
	if _, err := Open(path); !errors.Is(err, ErrUpgradePending) {
		t.Fatalf("Open = %v, want ErrUpgradePending", err)
	}
	if res, err := Upgrade(path, false); err != nil || !res.Upgraded || res.Warning != "" {
		t.Fatalf("Upgrade = %+v, %v", res, err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkSnapshots(t, db, want, "after the upgrade")
	assertNoOrphans(t, db, "the upgrade")

	distinct := map[contentDigest]bool{}
	for _, files := range want {
		for _, f := range files {
			distinct[digestContent(f.Symbols, f.Refs)] = true
		}
	}
	if got := contentCount(t, db); got != len(distinct) {
		t.Errorf("contents = %d, want %d distinct", got, len(distinct))
	}

	// The writers hash as the migration does: writing the same files again adds
	// no content.
	for id, files := range want {
		meta, err := db.GetByID(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.SaveSnapshot(meta.RepoID, "", "again", "/r", &ir.IR{RootHash: "h", Files: files}); err != nil {
			t.Fatal(err)
		}
		if meta.Label == autoSnapshotLabel {
			old := fileRows(t, db, id)
			rolled, err := db.RollAutoSnapshot(meta.RepoID, "", "/r", &ir.IR{RootHash: "h", Files: files})
			if err != nil {
				t.Fatal(err)
			}
			if got := fileRows(t, db, rolled); !maps.Equal(got, old) {
				t.Errorf("rolling an unchanged snapshot rewrote files: %v, want %v", got, old)
			}
		}
	}
	if got := contentCount(t, db); got != len(distinct) {
		t.Errorf("contents = %d after writing the same files again, want %d", got, len(distinct))
	}
}

// A V9 store that was damaged or tampered with can hold rows of files that no
// longer exist. Nothing could read them, and they must not stop the upgrade.
func TestMigrateV10SkipsRowsWithoutFile(t *testing.T) {
	path, want := v9Store(t)
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{0, 7, 99999} {
		if id == 7 { // in the middle: drop the file, keep its rows
			for sid, files := range want {
				var p string
				if conn.QueryRow(`SELECT path FROM files WHERE id = 7 AND snapshot_id = ?`, sid).Scan(&p) == nil {
					delete(files, p)
				}
			}
			_, err = conn.Exec(`DELETE FROM files WHERE id = 7`)
		} else {
			_, err = conn.Exec(`INSERT INTO symbols (file_id, name, kind) VALUES (?, 'Lost', 'function'); INSERT INTO refs (file_id, name) VALUES (?, 'Lost')`, id, id)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	conn.Close()
	if _, err := Upgrade(path, false); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkSnapshots(t, db, want, "after the upgrade")
	assertNoOrphans(t, db, "the upgrade")
}

// Every process that finds the V9 store at once either upgrades it or is told
// that an upgrade is pending or running, and the result is the same store.
func TestMigrateV10Concurrently(t *testing.T) {
	path, want := v9Store(t)
	const n = 8
	upgraded := make([]bool, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				res, err := Upgrade(path, false)
				upgraded[i], errs[i] = res.Upgraded, err
				return
			}
			db, err := OpenFast(path)
			if err == nil {
				db.Close()
			} else if !errors.Is(err, ErrUpgradePending) {
				errs[i] = err
			}
		}()
	}
	wg.Wait()
	done := 0
	for i := range n {
		if upgraded[i] {
			done++
		} else if errs[i] != nil && !errors.Is(errs[i], ErrUpgradeBusy) && !errors.Is(errs[i], ErrUpgradeInProgress) {
			t.Errorf("process %d: %v", i, errs[i])
		}
	}
	if done != 1 {
		t.Errorf("%d upgrades ran, want 1", done)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkSnapshots(t, db, want, "after concurrent upgrades")
	assertNoOrphans(t, db, "concurrent upgrades")
}

// If the new rows do not add up, the store stays at V9 with everything in it.
func TestMigrateV10StopsOnAMismatch(t *testing.T) {
	path, want := v9Store(t)
	old := migrations[9]
	defer func() { migrations[9] = old }()
	migrations[9] = func(tx *sql.Tx) error {
		// A symbol that arrives between the read and the check stands for any bug
		// that loses one.
		if _, err := tx.Exec(`CREATE TEMP TRIGGER late AFTER UPDATE ON files WHEN NEW.id = 1
			BEGIN INSERT INTO symbols (file_id, name, kind) VALUES (1, 'Late', 'function'); END`); err != nil {
			return err
		}
		return old(tx)
	}
	if _, err := Upgrade(path, false); err == nil || !strings.Contains(err.Error(), "symbols do not add up") {
		t.Fatalf("Upgrade = %v, want a count mismatch", err)
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var version, symbols, tables int
	if err := conn.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version), (SELECT COUNT(*) FROM symbols),
		(SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'content%')`).Scan(&version, &symbols, &tables); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, files := range want {
		for _, f := range files {
			n += len(f.Symbols)
		}
	}
	if version != 9 || symbols != n || tables != 0 {
		t.Errorf("after a failed upgrade: v%d, %d symbols, %d new tables; want v9, %d, 0", version, symbols, tables, n)
	}
}

// Contents shared between snapshots and repos survive every kind of delete that
// removes only some of their users, and go with the last one.
func TestSharedContentsOutliveOtherUsers(t *testing.T) {
	db, _ := openTemp(t)
	files := func(own string) *ir.IR {
		return &ir.IR{RootHash: own, Files: map[string]ir.FileIR{
			"shared.go": {Hash: "s", Symbols: fnsToSymbols([]string{"Shared"}), Refs: []string{"Call"}},
			"own.go":    {Hash: own, Symbols: fnsToSymbols([]string{"Own" + own})},
		}}
	}
	a, _ := db.EnrollRepo("a", "/a", "", 0)
	b, _ := db.EnrollRepo("b", "/b", "", 0)
	check := func(after string, contents int, live ...int64) {
		t.Helper()
		assertNoOrphans(t, db, after)
		if got := contentCount(t, db); got != contents {
			t.Errorf("after %s: %d contents, want %d", after, got, contents)
		}
		for _, id := range live {
			defs, err := db.DefsOfName(id, "Shared")
			refs, err2 := db.RefsToName(id, "Call")
			if err != nil || err2 != nil || len(defs) != 1 || len(refs) != 1 {
				t.Errorf("after %s: snapshot %d lost shared content: %v %v (%v, %v)", after, id, defs, refs, err, err2)
			}
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	kept, err := db.SaveSnapshot(b, "", "manual", "/b", files("b1"))
	must(err)
	_, err = db.RollAutoSnapshot(a, "", "/a", files("a1"))
	must(err)
	auto, err := db.RollAutoSnapshot(a, "", "/a", files("a2"))
	must(err)
	check("a roll", 3, kept, auto)
	for i := 1; i <= 3; i++ {
		_, _, err = db.SaveReindexSnapshot(a, "", "/a", files(fmt.Sprint("i", i)))
		must(err)
	}
	check("three reindexes", 6, kept, auto)
	_, err = db.PruneReindexSnapshots(a, 1)
	must(err)
	check("prune", 4, kept, auto)
	must(db.DeleteAutoSnapshots(a))
	check("deleting the auto snapshot", 3, kept)
	must(db.PurgeRepo(a))
	check("purging one repo", 2, kept)
	must(db.PurgeRepo(b))
	check("purging the last user", 0)
}

// A comment edit changes a file but not its symbols, so the row they share stays.
func TestRollKeepsContentOfACommentEdit(t *testing.T) {
	db, _ := openTemp(t)
	id := enrollForDedup(t, db, "r")
	irData := makeIR("h1", "A")
	contentID := func(snap int64) (c int64) {
		t.Helper()
		if err := db.conn.QueryRow(`SELECT content_id FROM files WHERE snapshot_id = ?`, snap).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	first, err := db.RollAutoSnapshot(id, "", "/r", irData)
	if err != nil {
		t.Fatal(err)
	}
	before := contentID(first)
	if _, err := db.conn.Exec(`CREATE TEMP TRIGGER rewritten AFTER INSERT ON contents BEGIN SELECT RAISE(ABORT, 'content written again'); END`); err != nil {
		t.Fatal(err)
	}
	second, err := db.RollAutoSnapshot(id, "", "/r", makeIR("h2", "A"))
	if err != nil {
		t.Fatal(err)
	}
	if got := contentID(second); got != before {
		t.Errorf("content_id = %d, want %d", got, before)
	}
}

func TestFileWithoutContentIsRefused(t *testing.T) {
	db, _ := openTemp(t)
	sid, err := db.SaveSnapshot(enrollForDedup(t, db, "r"), "", "m", "/r", makeIR("h", "A"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`INSERT INTO files (snapshot_id, path, content_hash) VALUES (?, 'x', 'h')`, sid); err == nil || !strings.Contains(err.Error(), "without content_id") {
		t.Errorf("insert without content_id: %v, want a refusal", err)
	}
}

// Different content must not share an encoding, whatever the names contain.
func TestDigestTellsContentsApart(t *testing.T) {
	sym := func(s ...string) (out []ir.Symbol) {
		for i := 0; i < len(s); i += 3 {
			out = append(out, ir.Symbol{Name: s[i], Kind: s[i+1], Hash: s[i+2]})
		}
		return out
	}
	seen := map[contentDigest]int{}
	for i, c := range []struct {
		symbols []ir.Symbol
		refs    []string
	}{
		{}, {refs: []string{""}}, {refs: []string{"", ""}},
		{symbols: sym("", "", "")},
		{symbols: sym("a", "b", "c")}, {symbols: sym("ab", "", "c")}, {symbols: sym("a", "bc", "")},
		{refs: []string{"a", "b", "c"}}, {refs: []string{"ab", "c"}}, {refs: []string{"b", "a", "c"}},
		{symbols: sym("a", "b", "c", "d", "e", "f")}, {symbols: sym("d", "e", "f", "a", "b", "c")},
		{symbols: sym("a", "b", "c"), refs: []string{"d", "e", "f"}},
		// Without the number of symbols, these two would share one encoding.
		{symbols: sym("\x03", "", "")}, {refs: []string{"\x00\x00\x00"}},
	} {
		d := digestContent(c.symbols, c.refs)
		if j, dup := seen[d]; dup {
			t.Errorf("contents %d and %d have the same digest", i, j)
		}
		seen[d] = i
	}
	if digestContent(nil, nil) != digestContent([]ir.Symbol{}, []string{}) {
		t.Error("nil and empty content differ")
	}
	in := []string{"b", "a", "b", "c", "a"}
	if got := uniqueRefs(in); !slices.Equal(got, []string{"b", "a", "c"}) || !slices.Equal(in, []string{"b", "a", "b", "c", "a"}) {
		t.Errorf("uniqueRefs = %v (input now %v)", got, in)
	}
}

// verify finds each kind of damage. Repair deletes only the snapshots that lost
// something, and the next write stores the content correctly again.
func TestVerifyAndRepairContents(t *testing.T) {
	const a = `(SELECT content_id FROM content_symbols WHERE name = 'A')`
	for name, c := range map[string]struct {
		damage string
		want   ContentReport // ids left out: the test compares how many
		lost   bool          // the "bad" snapshot cannot be saved
	}{
		"lost symbol":                {`DELETE FROM content_symbols WHERE name = 'A'`, ContentReport{Contents: 2, Damaged: []int64{1}, Snapshots: 1}, true},
		"changed name":               {`UPDATE content_symbols SET name = 'Z' WHERE name = 'A'`, ContentReport{Contents: 2, Damaged: []int64{1}, Snapshots: 1}, true},
		"extra ref":                  {`INSERT INTO content_refs (content_id, name) VALUES (` + a + `, 'Extra')`, ContentReport{Contents: 2, Damaged: []int64{1}, Snapshots: 1}, true},
		"swapped order":              {`UPDATE content_symbols SET id = id + 1000 WHERE name = 'A'`, ContentReport{Contents: 2, Damaged: []int64{1}, Snapshots: 1}, true},
		"wrong count":                {`UPDATE contents SET symbol_count = 9 WHERE id = ` + a, ContentReport{Contents: 2, Miscounted: []int64{1}}, false},
		"lost content":               {`DELETE FROM contents WHERE id = ` + a, ContentReport{Contents: 1, LostFiles: 1, Snapshots: 1, Stray: 2}, true},
		"no content id":              {`UPDATE files SET content_id = NULL WHERE content_id = ` + a, ContentReport{Contents: 2, LostFiles: 1, Snapshots: 1, Unused: 1}, true},
		"stray symbol":               {`INSERT INTO content_symbols (content_id, name, kind, sig_hash) VALUES (99, 'GHOST', 'function', '')`, ContentReport{Contents: 2, Stray: 1}, false},
		"lost snapshot":              {`DELETE FROM snapshots WHERE label = 'bad'`, ContentReport{Contents: 2, Stray: 1}, true},
		"lost snapshot and symbol":   {`DELETE FROM snapshots WHERE label = 'bad'; DELETE FROM content_symbols WHERE name = 'A'`, ContentReport{Contents: 2, Damaged: []int64{1}, Stray: 1}, true},
		"lost snapshot and contents": {`DELETE FROM snapshots WHERE label = 'bad'; DELETE FROM contents WHERE id = ` + a, ContentReport{Contents: 1, LostFiles: 1, Stray: 3}, true},
		"stray ref":                  {`INSERT INTO content_refs (content_id, name) VALUES (99, 'GHOST')`, ContentReport{Contents: 2, Stray: 1}, false},
		"unused contents":            {`INSERT INTO contents (digest, symbol_count, ref_count) VALUES (x'e3', 0, 0)`, ContentReport{Contents: 3, Damaged: []int64{1}, Unused: 1}, false},
	} {
		t.Run(name, func(t *testing.T) {
			db, path := openTemp(t)
			id := enrollForDedup(t, db, "r")
			bad := makeIR("h1", "A", "B")
			badID, err := db.SaveSnapshot(id, "", "bad", "/r", bad)
			if err != nil {
				t.Fatal(err)
			}
			good, err := db.SaveSnapshot(id, "", "good", "/r", makeIR("h2", "C"))
			if err != nil {
				t.Fatal(err)
			}
			// Another program, such as the sqlite3 shell, does not enforce foreign keys.
			conn, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := conn.Exec(c.damage); err != nil {
				t.Fatal(err)
			}
			check := func(what string, got ContentReport, err error) {
				t.Helper()
				if err != nil || len(got.Damaged) != len(c.want.Damaged) || len(got.Miscounted) != len(c.want.Miscounted) {
					t.Fatalf("%s = %+v, %v; want %+v", what, got, err, c.want)
				}
				got.Damaged, got.Miscounted = c.want.Damaged, c.want.Miscounted
				if !reflect.DeepEqual(got, c.want) {
					t.Fatalf("%s = %+v, want %+v", what, got, c.want)
				}
			}
			r, err := db.VerifyContents()
			check("VerifyContents", r, err)
			if n, err := db.DamagedContents(); err != nil || c.want.LostFiles > 0 && n != c.want.LostFiles {
				t.Errorf("DamagedContents = %d, %v; want %d", n, err, c.want.LostFiles)
			}
			r, err = db.RepairContents()
			check("RepairContents", r, err)
			assertNoOrphans(t, db, "repair")

			metas, err := db.List(id, 10)
			if err != nil {
				t.Fatal(err)
			}
			var kept []int64
			for _, m := range metas {
				kept = append(kept, m.ID)
			}
			slices.Sort(kept)
			want := []int64{badID, good}
			if c.lost {
				want = []int64{good}
			}
			if !slices.Equal(kept, want) {
				t.Fatalf("snapshots after repair = %v, want %v", kept, want)
			}
			again, err := db.SaveSnapshot(id, "", "again", "/r", bad)
			if err != nil {
				t.Fatal(err)
			}
			if got := storedFiles(t, db, again); !sameFiles(got, bad.Files) {
				t.Errorf("stored after repair = %v, want %v", got, bad.Files)
			}
			assertNoOrphans(t, db, "writing the content again")
		})
	}
}

// Verify must not stop the editing hooks, so it must not need the write lock:
// it works even while another process holds that.
func TestVerifyTakesNoWriteLock(t *testing.T) {
	db, path := openTemp(t)
	if _, err := db.SaveSnapshot(enrollForDedup(t, db, "r"), "", "m", "/r", makeIR("h", "A")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`PRAGMA busy_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", storeDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if r, err := db.VerifyContents(); err != nil || !r.Sound() {
		t.Errorf("VerifyContents during a write = %+v, %v", r, err)
	}
	if _, err := db.conn.Begin(); err == nil {
		t.Error("the other process did not hold the write lock")
	}
}

// If a contents row is lost, the files that point at it must not come to show
// the next content stored.
func TestContentIDsAreNotReused(t *testing.T) {
	db, path := openTemp(t)
	id := enrollForDedup(t, db, "r")
	old, err := db.SaveSnapshot(id, "", "old", "/r", makeIR("h1", "A"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`DELETE FROM contents; DELETE FROM content_symbols; DELETE FROM content_refs`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSnapshot(id, "", "new", "/r", makeIR("h2", "New")); err != nil {
		t.Fatal(err)
	}
	if got, err := db.DefsOfName(old, "New"); err != nil || len(got) != 0 {
		t.Errorf("the old snapshot shows the new content: %v, %v", got, err)
	}
}
