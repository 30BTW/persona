//go:build windows

package linkbrowser

import (
	"os/exec"
	"syscall"
)

// CREATE_NEW_PROCESS_GROUP detaches the browser from the node's console group.
const createNewProcessGroup = 0x00000200

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
}
