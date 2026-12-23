package ir

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveRefusesIndexLoadWouldReject(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".ai", "ir.json")
	x := &IR{Version: IRVersion, Files: map[string]FileIR{"a.go": {Hash: "h"}}}
	if err := x.save(path, 10); !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the refused index was written")
	}
	if err := x.SaveReadable(path); err != nil {
		t.Errorf("a small index: %v", err)
	}
}

// TestSaveDoesNotRecreateRoot: a worktree removed during a build must stay gone.
func TestSaveDoesNotRecreateRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "gone")
	x := &IR{Version: IRVersion}
	if err := x.Save(filepath.Join(root, ".ai", "ir.json")); err == nil {
		t.Error("saving under a missing root succeeded")
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("the missing root was created")
	}
}

func TestRemoveSavedKeepsOtherFiles(t *testing.T) {
	root := t.TempDir()
	x := &IR{Version: IRVersion}
	if err := x.Save(filepath.Join(root, ".ai", "ir.json")); err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(root, ".ai", "rules.md")
	if err := os.WriteFile(rules, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	RemoveSaved(root)
	if _, err := os.Stat(rules); err != nil {
		t.Errorf("another file in .ai was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".ai", "ir.json")); err == nil {
		t.Error("ir.json is still there")
	}

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Skip(err)
	}
	RemoveSaved(link)
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("the link to the root was removed: %v", err)
	}
}

func TestParseTimeout(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want time.Duration
		ok   bool
	}{
		{"", 0, true}, {" 5m ", 5 * time.Minute, true},
		{"0", Unbounded, true}, {"OFF", Unbounded, true}, {"none", Unbounded, true},
		{"-5m", 0, false}, {"soon", 0, false},
	} {
		if got, err := ParseTimeout(tc.raw); got != tc.want || (err == nil) != tc.ok {
			t.Errorf("ParseTimeout(%q) = %v, %v", tc.raw, got, err)
		}
	}
}
