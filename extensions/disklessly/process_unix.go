//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"os/exec"
	"syscall"
)

// prepareLocalProcess puts a local probe in its own process group so a timeout kills child du/find
// processes instead of leaving them running against disk I/O after the shell exits.
func prepareLocalProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
