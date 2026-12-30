//go:build !windows

package linkbrowser

import (
	"os/exec"
	"syscall"
)

// detach puts the browser in its own process group and discards the node's standard streams so it never inherits the
// node socket pipes.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
}
