//go:build unix

package main

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inth3shadows/runecho/internal/store"
)

// timedOutOutcome runs one PostToolUse for file under a short guardTimeout and
// returns the timeout record. The abandoned hook body is waited for after
// release, so it never outlives the test's temp directories.
func timedOutOutcome(t *testing.T, file string, release func()) map[string]any {
	t.Helper()
	old := guardTimeout
	guardTimeout = 700 * time.Millisecond
	t.Cleanup(func() { guardTimeout = old })

	payload := fmt.Sprintf(`{"session_id":"s","tool_name":"Write","tool_input":{"file_path":%q,"content":"x"}}`, file)
	done := make(chan struct{})
	deferOnPanic("outcome-mode", io.Discard, func(io.Writer) int {
		defer close(done)
		return runOutcomeMode(strings.NewReader(payload))
	})
	rec := readLastDecisionLog(t)
	release()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the abandoned hook body never finished after release")
	}
	if rec["reason"] != "timeout" || rec["mode"] != "outcome" {
		t.Fatalf("last record is not an outcome timeout: %v", rec)
	}
	return rec
}

// TestOutcomeTimeoutNamesStepAndFile: a timed-out PostToolUse must say which
// file it was refreshing and where it was, or a slow index build, a held lock
// and a slow store write all log the same record (#580).
func TestOutcomeTimeoutNamesStepAndFile(t *testing.T) {
	// setup enrolls a one-file repo that already has an index, edits the file,
	// and returns it with the store directory and index path.
	setup := func(t *testing.T) (file, home, irPath string) {
		t.Helper()
		isolateDecisionSession(t)
		t.Setenv("RUNECHO_DEBUG", "")
		repo := t.TempDir()
		gitInit(t, repo)
		home = t.TempDir()
		t.Setenv("RUNECHO_HOME", home)
		file = filepath.Join(repo, "a.go")
		e6Write(t, file, "package x\n\nfunc A() {}\n")
		enrollForRefresh(t, home, repo)
		if got := refreshIRForFile(file); got != "build-start" {
			t.Fatalf("setup refresh = %q, want build-start", got)
		}
		e6Write(t, file, "package x\n\nfunc A() {}\n\nfunc B() {}\n")
		return file, home, filepath.Join(repo, ".ai", "ir.json")
	}
	check := func(t *testing.T, rec map[string]any, file, step string) {
		t.Helper()
		if rec["file"] != file || rec["step"] != step {
			t.Errorf("file = %v, step = %v; want %s, %s", rec["file"], rec["step"], file, step)
		}
	}

	t.Run("lock-wait", func(t *testing.T) {
		file, home, _ := setup(t)
		locks, err := filepath.Glob(filepath.Join(home, "e6-refresh-*.lock"))
		if err != nil || len(locks) != 1 {
			t.Fatalf("refresh locks = %v, %v; want one", locks, err)
		}
		held, free := make(chan struct{}), make(chan struct{})
		go store.WithFileLock(locks[0], func() { close(held); <-free })
		<-held
		check(t, timedOutOutcome(t, file, func() { close(free) }), file, "lock-wait")
	})

	t.Run("load", func(t *testing.T) {
		file, _, irPath := setup(t)
		if err := os.Remove(irPath); err != nil {
			t.Fatal(err)
		}
		replaceStartBuild(t) // a build would open the FIFO again, and wait forever
		// Opening a FIFO for reading blocks until something opens it to write.
		if err := syscall.Mkfifo(irPath, 0o600); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		rec := timedOutOutcome(t, file, func() {
			w, err := os.OpenFile(irPath, os.O_WRONLY, 0)
			if err != nil {
				t.Errorf("release fifo: %v", err)
				return
			}
			w.Close()
		})
		check(t, rec, file, "load")
	})

	t.Run("roll", func(t *testing.T) {
		file, home, _ := setup(t)
		conn, err := sql.Open("sqlite", filepath.Join(home, "history.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetMaxOpenConns(1)
		if _, err := conn.Exec("BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		rec := timedOutOutcome(t, file, func() {
			if _, err := conn.Exec("ROLLBACK"); err != nil {
				t.Errorf("release store: %v", err)
			}
		})
		check(t, rec, file, "roll")
	})

	// A hook that stalls before its payload is decoded has no file, and must not
	// report the one an earlier run in this process refreshed.
	t.Run("before decode", func(t *testing.T) {
		setup(t)
		old := guardTimeout
		guardTimeout = 300 * time.Millisecond
		t.Cleanup(func() { guardTimeout = old })
		deferOnPanic("outcome-mode", io.Discard, func(io.Writer) int { return runOutcomeMode(blockForever{}) })
		rec := readLastDecisionLog(t)
		if rec["reason"] != "timeout" || rec["file"] != nil || rec["step"] != nil {
			t.Errorf("record = %v, want a timeout with no file and no step", rec)
		}
	})

	// contractAskStillStands reads a file-less hook timeout as "an unknown edit
	// may have answered this ask", so a PreToolUse timeout must stay file-less.
	t.Run("hook mode stays file-less", func(t *testing.T) {
		setup(t)
		old := guardTimeout
		guardTimeout = 300 * time.Millisecond
		t.Cleanup(func() { guardTimeout = old })
		deferOnPanic("hook-mode", io.Discard, func(io.Writer) int { select {} })
		rec := readLastDecisionLog(t)
		if rec["mode"] != "hook" || rec["reason"] != "timeout" || rec["file"] != nil || rec["step"] != nil {
			t.Errorf("record = %v, want a hook timeout with no file and no step", rec)
		}
	})
}

// TestRefreshSteps_InOrder pins every step on each path through the refresh,
// and whether ir.json was on disk when it began, which places the save.
func TestRefreshSteps_InOrder(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	gitInit(t, repo)
	t.Setenv("RUNECHO_HOME", home)
	file := filepath.Join(repo, "a.go")
	e6Write(t, file, "package x\n\nfunc A() {}\n")
	enrollForRefresh(t, home, repo)

	wal := filepath.Join(home, "history.db-wal")
	var got []string
	refreshStepHook = func(step string) {
		if _, err := os.Stat(filepath.Join(repo, ".ai", "ir.json")); err == nil {
			step += "+ir"
		}
		got = append(got, step)
		// "close" must be announced while the store is still open.
		if _, err := os.Stat(wal); strings.HasPrefix(step, "close") && err != nil {
			t.Errorf("at %s the store is already closed: %v", step, err)
		}
	}
	t.Cleanup(func() { refreshStepHook = nil })

	for _, tc := range []struct{ file, outcome, steps string }{
		{file, "build-start", "resolve lock-wait load parse build close+ir"},
		{file, "unchanged", "resolve+ir lock-wait+ir load+ir parse+ir build+ir close+ir"},
		{filepath.Join(t.TempDir(), "b.go"), "no-repo", "resolve+ir close+ir"},
	} {
		got = nil
		if outcome := refreshIRForFile(tc.file); outcome != tc.outcome {
			t.Fatalf("outcome = %q, want %q", outcome, tc.outcome)
		}
		if _, err := os.Stat(wal); err == nil {
			t.Errorf("%s: the store is still open after the refresh", tc.outcome)
		}
		if steps := strings.Join(got, " "); steps != tc.steps {
			t.Errorf("%s: steps = %q, want %q", tc.outcome, steps, tc.steps)
		}
	}
}
