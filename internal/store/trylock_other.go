//go:build !unix

package store

// CanLock reports whether this platform has the file locks TryFileLock needs.
const CanLock = false

// TryFileLock has no lock to take here; it always succeeds.
func TryFileLock(string) (release func(), ok bool) { return func() {}, true }
