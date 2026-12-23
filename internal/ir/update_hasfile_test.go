package ir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHasFile(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, link := filepath.Join(base, "root"), filepath.Join(base, "link")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	index := &IR{Files: map[string]FileIR{"sub/a.go": {}}}
	for _, tc := range []struct {
		root, file string
		want       bool
	}{
		{root, filepath.Join(root, "sub", "a.go"), true},
		{root, filepath.Join(link, "sub", "a.go"), true},
		{link, filepath.Join(root, "sub", "a.go"), true},
		{link, filepath.Join(link, "sub", "a.go"), true},
		{root, filepath.Join(root, "README.md"), false},
		{root, filepath.Join(base, "sub", "a.go"), false},
	} {
		if got := index.HasFile(tc.root, tc.file); got != tc.want {
			t.Errorf("HasFile(%s, %s) = %v, want %v", tc.root, tc.file, got, tc.want)
		}
	}
}
