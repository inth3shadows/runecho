//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// startDetachedBuild runs this binary's --build-index in its own session, so it
// outlives the hook and any signal sent to the hook's process group. Its
// standard streams are null: an inherited pipe would keep the hook's caller
// waiting for the build.
func startDetachedBuild(root, repoName string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "--"+buildIndexFlag+"="+root, "--", repoName)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
