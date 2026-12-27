//go:build linux || darwin || freebsd

package snapshot

import "syscall"

func diskFree(path string) (uint64, error) {
	var stat syscall.Statfs_t
	err := syscall.Statfs(path, &stat)
	return uint64(stat.Bavail) * uint64(stat.Bsize), err
}
