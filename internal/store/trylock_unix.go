//go:build unix

package store

import (
	"os"
	"syscall"
)

// CanLock reports whether this platform has the file locks TryFileLock needs.
const CanLock = true

// TryFileLock takes an exclusive lock on lockPath without waiting. ok=false means
// another process holds it. An error opening or locking the file is not
// contention: the caller runs unlocked, as WithFileLock does.
func TryFileLock(lockPath string) (release func(), ok bool) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, false
		}
		return func() {}, true
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
}
