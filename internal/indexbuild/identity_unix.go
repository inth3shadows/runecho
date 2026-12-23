//go:build unix

package indexbuild

import (
	"fmt"
	"os"
	"syscall"
)

// fileID tells a directory from a later one at the same path.
func fileID(fi os.FileInfo) string {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
	}
	return ""
}
