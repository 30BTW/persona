//go:build !unix

package node

import "errors"

// ResidentHandoverSupported gates Unix in-place exec listener/lock descriptor handover.
// Windows uses Spawn handover (exit with nodeproto.RestartExitCode and supervisor relaunch)
// rather than exec, so this remains false here.
const ResidentHandoverSupported = false

// SocketHandoverSupported: there is no exec here, so listener descriptors are not inherited
// across exec; the replacement node rebuilds its local sockets cleanly instead (restartmark.go
// and MCP redial cover the short supervisor restart window).
const SocketHandoverSupported = false

// SpawnHandoverSupported reports that this non-Unix platform hands sessions over through the
// sessionhost/handover snapshot + supervisor Spawn path rather than in-place exec.
const SpawnHandoverSupported = true

type ResidentFiles struct{}

func inheritedResidentTransport(string) (*ResidentTransport, bool, error) { return nil, false, nil }
func (*ResidentTransport) PrepareExec(bool) (*ResidentFiles, error) {
	return nil, errors.New("resident listener handover requires Unix")
}
func (*ResidentFiles) Close() {}
func (*ResidentFiles) Exec(string, []string, []string) error {
	return errors.New("resident listener handover requires Unix")
}

// PrepareSpawnClose closes the attach listener and releases its run lock ahead of a Windows
// Spawn exit (os.Exit skips deferred transport.Close), so the supervisor-started replacement
// node can bind cleanly without racing on the lock file.
func (t *ResidentTransport) PrepareSpawnClose() {
	if t == nil {
		return
	}
	if t.Listener != nil {
		_ = t.Listener.Close()
	}
	if t.lock != nil {
		_ = t.lock.Close()
	}
}
