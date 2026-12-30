package linkbrowser

import (
	"context"
	"os/exec"
)

// launchBrowser starts the browser detached from the node's process lifecycle. The command is built from an argv
// slice; the URL is never concatenated into a shell string. It is a variable so tests can capture argv without starting
// a real browser.
var launchBrowser = func(_ context.Context, exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	// Reap the child when it exits without holding the node's request open.
	go func() { _ = cmd.Wait() }()
	return nil
}
