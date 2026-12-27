package mcp

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inth3shadows/runecho/internal/snapshot"
)

// setVersion changes the store's schema version the way another process would:
// over its own connection.
func setVersion(t *testing.T, o *Oracle, version int) {
	t.Helper()
	conn, err := sql.Open("sqlite", o.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(fmt.Sprintf("PRAGMA busy_timeout=5000; PRAGMA user_version=%d", version)); err != nil {
		t.Fatal(err)
	}
}

// callServer goes through tools/call, so it covers what Register wired.
func callServer(t *testing.T, s *Server, tool string) (text string, isErr bool) {
	t.Helper()
	resp, _ := s.callTool(json.RawMessage("1"), json.RawMessage(`{"name":"`+tool+`","arguments":{"repo":"demo"}}`))
	res, ok := resp.Result.(ToolResult)
	if !ok {
		t.Fatalf("%s: no tool result: %+v", tool, resp)
	}
	return res.Content[0].Text, res.IsError
}

// A server outlives an upgrade of the store. Every tool must say so, health
// included, and none may answer from a schema it does not know (#441).
func TestToolsRefuseAStoreUpgradedUnderneath(t *testing.T) {
	o, _, _ := newOracleRepo(t)
	s := NewServer("t", "v")
	o.Register(s)
	if text, isErr := callServer(t, s, "health"); isErr {
		t.Fatalf("health before the upgrade: %s", text)
	}
	setVersion(t, o, snapshot.SchemaVersion+1)
	for _, tool := range s.order {
		if text, isErr := callServer(t, s, tool); !isErr || !strings.Contains(text, "restart runecho-mcp") {
			t.Errorf("%s: isError=%v %q, want advice to restart", tool, isErr, text)
		}
	}
	setVersion(t, o, snapshot.SchemaVersion)
	if text, isErr := callServer(t, s, "hash"); isErr {
		t.Errorf("hash once the version matches again: %s", text)
	}
}

// The upgrade can also commit while a tool runs, whatever the tool then returns.
func TestUpgradeDuringACall(t *testing.T) {
	for name, result := range map[string]error{"answer": nil, "error": errors.New("no such table: symbols")} {
		t.Run(name, func(t *testing.T) {
			o, _, _ := newOracleRepo(t)
			text, err := o.guarded(func(json.RawMessage) (string, error) {
				setVersion(t, o, snapshot.SchemaVersion+1)
				return "stale", result
			})(nil)
			if text != "" || err == nil || !strings.Contains(err.Error(), "restart runecho-mcp") {
				t.Errorf("got %q, %v; want only advice to restart", text, err)
			}
		})
	}
}

// A tool's own error passes through unchanged when the store did not move.
func TestGuardedKeepsToolErrors(t *testing.T) {
	o, _, _ := newOracleRepo(t)
	want := errors.New("tool error")
	if _, err := o.guarded(func(json.RawMessage) (string, error) { return "", want })(nil); err != want {
		t.Errorf("got %v, want %v", err, want)
	}
}

// An answer read from a store whose version cannot be confirmed is not returned.
func TestUnreadableVersionAfterACall(t *testing.T) {
	o, _, _ := newOracleRepo(t)
	text, err := o.guarded(func(json.RawMessage) (string, error) {
		return "unconfirmed", o.db.Close()
	})(nil)
	if text != "" || err == nil {
		t.Errorf("got %q, %v; want an error and no answer", text, err)
	}
}

// A call can arrive in the middle of a restore, when the store's file is away,
// empty, or not a store yet. It must not start a new store there: that store's
// WAL would be replayed over the restored copy.
func TestCallsDuringARestoreCreateNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.db")
	o := NewOracle(nil, path)
	defer o.Close()
	s := NewServer("t", "v")
	o.Register(s)
	check := func(state string, want int64) {
		t.Helper()
		if text, isErr := callServer(t, s, "health"); !isErr {
			t.Errorf("%s: health answered: %s", state, text)
		}
		if info, err := os.Stat(path); err == nil && info.Size() != want || err != nil && want >= 0 {
			t.Errorf("%s: the call changed the store's file: %v, %v", state, info, err)
		}
		if _, err := os.Stat(path + "-wal"); err == nil {
			t.Errorf("%s: the call left a WAL", state)
		}
	}
	check("missing", -1)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check("empty", 0)

	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec("CREATE TABLE t(x)")
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	check("no schema", info.Size())
}

// When another process writes an older store over this one through SQLite, the
// next call says how to update it and leaves it alone.
func TestOlderStoreIsNotMigrated(t *testing.T) {
	o, _, _ := newOracleRepo(t)
	defer o.Close()
	s := NewServer("t", "v")
	o.Register(s)
	setVersion(t, o, snapshot.SchemaVersion-1)
	for range 2 {
		if text, isErr := callServer(t, s, "health"); !isErr || !strings.Contains(text, "runecho-ir repo list") {
			t.Errorf("health = %s (isError=%v), want how to update the store", text, isErr)
		}
	}
	db, err := snapshot.OpenFast(o.dbPath) // what that command does
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if text, isErr := callServer(t, s, "hash"); isErr {
		t.Errorf("hash once the store is updated: %s", text)
	}
}

// The older store can also arrive while a tool runs.
func TestOlderStoreDuringACall(t *testing.T) {
	o, _, _ := newOracleRepo(t)
	defer o.Close()
	text, err := o.guarded(func(json.RawMessage) (string, error) {
		setVersion(t, o, snapshot.SchemaVersion-1)
		return "old", nil
	})(nil)
	if text != "" || err == nil || !strings.Contains(err.Error(), "call it again") {
		t.Errorf("got %q, %v; want no answer", text, err)
	}
}

// Without a store yet (a pending upgrade at startup), every call tries again.
func TestStoreOpensOnceItCan(t *testing.T) {
	ready, _, _ := newOracleRepo(t)
	setVersion(t, ready, snapshot.SchemaVersion+1)
	o := NewOracle(nil, ready.dbPath)
	defer o.Close()
	s := NewServer("t", "v")
	o.Register(s)
	if text, isErr := callServer(t, s, "health"); !isErr {
		t.Fatalf("health answered from a store that does not open: %s", text)
	}
	setVersion(t, ready, snapshot.SchemaVersion)
	if text, isErr := callServer(t, s, "hash"); isErr {
		t.Errorf("hash once the store opens: %s", text)
	}
}
