//go:build unix

package tuisubmit

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const journalLocks = true

func lockTUIInputs(ctx context.Context, path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if waitTUIRecovery(ctx, func() bool {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		return !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR)
	}) && err == nil {
		return f, nil
	}
	_ = f.Close()
	return nil, errors.Join(err, ctx.Err())
}

func tuiPaneProcessGone(pane InputPane) bool {
	if pane.pid <= 1 {
		return false
	}
	current := CaptureInputPane(pane.pid)
	if pane.boot != "" && current.boot != "" && pane.boot != current.boot {
		return true
	}
	if pane.start != "" && current.start != "" && pane.start != current.start {
		return true
	}
	// An inaccessible PID is still uncertain, and a surviving process group
	// may contain Claude even after its leader has gone.
	return errors.Is(unix.Kill(pane.pid, 0), unix.ESRCH) && errors.Is(unix.Kill(-pane.pid, 0), unix.ESRCH)
}
