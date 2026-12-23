//go:build unix

package main

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
)

// TestDetachClosesLeakedDescriptors: a build that inherits a pipe its caller
// leaked keeps that caller waiting until it ends.
func TestDetachClosesLeakedDescriptors(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	fd, err := syscall.Dup(int(w.Fd())) // a duplicate is not close-on-exec
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	inherited := func() bool {
		cmd := exec.Command("sh", "-c", "[ -e /dev/fd/$1 ]", "sh", strconv.Itoa(fd))
		return cmd.Run() == nil
	}
	if !inherited() {
		t.Skip("cannot observe inherited descriptors here")
	}
	closeLeaked()
	if inherited() {
		t.Error("a child still inherits the leaked descriptor")
	}
}
