//go:build unix

package main

import (
	"os/exec"
	"syscall"
	"time"
)

// killGroupOnCancel makes a context timeout on cmd a HARD limit. exec's default
// cancel kills only the direct child — bash — while the `go build` processes
// install.sh started keep running and keep the output pipe open, so Wait would
// block until they finished on their own (#375 review: a 1s context on
// `bash -c "sleep 6"` returned after 6s). Running the child in its own process
// group and killing the whole group ends the builds too; WaitDelay bounds any
// straggler still holding a pipe.
func killGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
}
