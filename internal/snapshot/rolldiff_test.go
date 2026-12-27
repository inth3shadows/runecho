package snapshot

import (
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"testing"

	"github.com/inth3shadows/runecho/internal/ir"
)

// fileRows returns path -> files.id for one snapshot.
func fileRows(t *testing.T, db *DB, snapshotID int64) map[string]int64 {
	t.Helper()
	rows, err := db.conn.Query(`SELECT path, id FROM files WHERE snapshot_id = ?`, snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var p string
		var id int64
		if err := rows.Scan(&p, &id); err != nil {
			t.Fatal(err)
		}
		if _, dup := out[p]; dup {
			t.Fatalf("snapshot %d holds %s twice", snapshotID, p)
		}
		out[p] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// storedFiles reads one snapshot back into the shape it was written from.
func storedFiles(t *testing.T, db *DB, snapshotID int64) map[string]ir.FileIR {
	t.Helper()
	out := map[string]ir.FileIR{}
	for path, id := range fileRows(t, db, snapshotID) {
		var f ir.FileIR
		if err := db.conn.QueryRow(`SELECT content_hash FROM files WHERE id = ?`, id).Scan(&f.Hash); err != nil {
			t.Fatal(err)
		}
		rows, err := db.conn.Query(`SELECT name, kind, sig_hash FROM content_symbols WHERE content_id = (SELECT content_id FROM files WHERE id = ?) ORDER BY id`, id)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s ir.Symbol
			if err := rows.Scan(&s.Name, &s.Kind, &s.Hash); err != nil {
				t.Fatal(err)
			}
			f.Symbols = append(f.Symbols, s)
		}
		rows.Close()
		rows, err = db.conn.Query(`SELECT name FROM content_refs WHERE content_id = (SELECT content_id FROM files WHERE id = ?) ORDER BY id`, id)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			f.Refs = append(f.Refs, n)
		}
		rows.Close()
		out[path] = f
	}
	return out
}

func sameFiles(a, b map[string]ir.FileIR) bool {
	return maps.EqualFunc(a, b, func(x, y ir.FileIR) bool {
		return x.Hash == y.Hash && slices.Equal(x.Symbols, y.Symbols) && slices.Equal(x.Refs, y.Refs)
	})
}

// TestRollAutoSnapshot_KeepsUnchangedFileRows: a roll rewrites only the files
// that differ, but under a new snapshot id, so a diff that already resolved the
// old one fails instead of mixing two versions (#580, #441).
func TestRollAutoSnapshot_KeepsUnchangedFileRows(t *testing.T) {
	db, _ := openTemp(t)
	id, err := db.EnrollRepo("r", "/tmp/r", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	irData := &ir.IR{Version: 1, RootHash: "h1", Files: map[string]ir.FileIR{
		"a.go": {Hash: "a1", Symbols: fnsToSymbols([]string{"A"}), Refs: []string{"B"}},
		"b.go": {Hash: "b1", Symbols: fnsToSymbols([]string{"B"})},
		"c.go": {Hash: "c1"}, // nothing but its hash marks it as gone later
	}}
	first, err := db.RollAutoSnapshot(id, "", "/tmp/r", irData)
	if err != nil {
		t.Fatal(err)
	}
	before, err := db.GetByID(first)
	if err != nil || before == nil {
		t.Fatalf("GetByID(%d) = %v, %v", first, before, err)
	}
	old := fileRows(t, db, first)

	irData.RootHash = "h2"
	irData.Files["a.go"] = ir.FileIR{Hash: "a2", Symbols: fnsToSymbols([]string{"A", "A2"})}
	delete(irData.Files, "c.go")
	second, err := db.RollAutoSnapshot(id, "", "/tmp/r2", irData)
	if err != nil {
		t.Fatal(err)
	}
	now := fileRows(t, db, second)
	if now["b.go"] != old["b.go"] {
		t.Errorf("unchanged b.go was rewritten: files.id %d -> %d", old["b.go"], now["b.go"])
	}
	if now["a.go"] == old["a.go"] {
		t.Error("changed a.go kept its old row")
	}
	if got := storedFiles(t, db, second); !sameFiles(got, irData.Files) {
		t.Errorf("stored = %v, want %v", got, irData.Files)
	}
	after, err := db.GetByID(second)
	if err != nil || after == nil || after.Root != "/tmp/r2" || after.RootHash != "h2" {
		t.Errorf("new snapshot = %+v, %v; want root /tmp/r2, hash h2", after, err)
	}
	if first == second {
		t.Error("the roll reused the snapshot id")
	}
	if _, err := db.DiffLive(*before, irData); !errors.Is(err, ErrSnapshotGone) {
		t.Errorf("diff against the replaced snapshot: err = %v, want ErrSnapshotGone", err)
	}
	assertNoOrphans(t, db, "a partial roll")
}

// TestRollAutoSnapshot_EqualsFullWrite: whatever the previous roll held, the
// store ends up as if the index had been written from scratch. That includes a
// file whose content hash is unchanged but whose symbols or refs are not: two
// worktrees can hold the same file read by different releases (#580).
func TestRollAutoSnapshot_EqualsFullWrite(t *testing.T) {
	db, _ := openTemp(t)
	id, err := db.EnrollRepo("r", "/tmp/r", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	const seed = 580
	r := rand.New(rand.NewSource(seed))
	symbols := func() []ir.Symbol {
		var out []ir.Symbol
		for i := r.Intn(4); i > 0; i-- {
			out = append(out, ir.Symbol{
				Name: fmt.Sprintf("S%d", r.Intn(6)),
				Kind: []string{"function", "class"}[r.Intn(2)],
				Hash: []string{"", "x", "y"}[r.Intn(3)],
			})
		}
		return out
	}
	refs := func() []string {
		var out []string
		for i := 0; i < 5; i++ {
			if r.Intn(2) == 0 {
				out = append(out, fmt.Sprintf("R%d", i))
			}
		}
		return out
	}
	files := map[string]ir.FileIR{}
	for round := 0; round < 150; round++ {
		for n := 1 + r.Intn(3); n > 0; n-- {
			p := fmt.Sprintf("f%d.go", r.Intn(12))
			f := files[p]
			switch r.Intn(7) {
			case 0:
				delete(files, p)
				continue
			case 1:
				f.Symbols = symbols() // same content hash
			case 2:
				f.Refs = refs() // same content hash
			case 3:
				f.Hash = fmt.Sprint(r.Int()) // same symbols and refs: a comment edit
			case 4: // only a symbol's own hash: two releases hashing bodies differently
				f.Symbols = append([]ir.Symbol(nil), f.Symbols...)
				if len(f.Symbols) > 0 {
					f.Symbols[r.Intn(len(f.Symbols))].Hash = fmt.Sprint(r.Int())
				}
			default:
				f = ir.FileIR{Hash: fmt.Sprint(r.Int()), Symbols: symbols(), Refs: refs()}
			}
			files[p] = f
		}
		sid, err := db.RollAutoSnapshot(id, "", "/tmp/r", &ir.IR{Version: 1, RootHash: fmt.Sprint(round), Files: files})
		if err != nil {
			t.Fatalf("seed %d round %d: %v", seed, round, err)
		}
		if got := storedFiles(t, db, sid); !sameFiles(got, files) {
			t.Fatalf("seed %d round %d:\nstored %v\nwant   %v", seed, round, got, files)
		}
	}
	assertNoOrphans(t, db, "150 rolls")
	if got := countLabel(t, db, id, autoSnapshotLabel); got != 1 {
		t.Errorf("auto snapshots = %d, want 1", got)
	}
}
