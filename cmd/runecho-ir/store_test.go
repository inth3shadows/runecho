package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
)

// store verify reports damage with a non-zero exit and changes nothing; with
// --repair it removes the damage.
func TestStoreVerify(t *testing.T) {
	home := t.TempDir()
	t.Setenv("RUNECHO_HOME", home)
	path := filepath.Join(home, "history.db")
	db, err := snapshot.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.EnrollRepo("r", "/r", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSnapshot(id, "", "m", "/r", &ir.IR{RootHash: "h", Files: map[string]ir.FileIR{
		"a.go": {Hash: "a", Symbols: []ir.Symbol{{Name: "A", Kind: "function"}}},
	}}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	run := func(args ...string) int {
		t.Helper()
		old := os.Args
		defer func() { os.Args = old }()
		os.Args = append([]string{"runecho-ir", "store"}, args...)
		return run()
	}
	if got := run("verify"); got != ExitOK {
		t.Errorf("verify on a sound store = %d", got)
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(`UPDATE content_symbols SET name = 'B'`)
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		args []string
		want int
	}{
		{[]string{"verify"}, ExitError},
		{[]string{"verify"}, ExitError}, // the first one repaired nothing
		{[]string{"verify", "--repiar"}, ExitError},
		{[]string{"verify", "--repair"}, ExitOK},
		{[]string{"verify"}, ExitOK},
		{nil, ExitError},
	} {
		if got := run(step.args...); got != step.want {
			t.Errorf("store %v = %d, want %d", step.args, got, step.want)
		}
	}
}
