//go:build !linux && !darwin

package node

import (
	"context"
	"os"
)

// agyPresenceLocks leaves the terminal's conversation unknown on platforms without an open-file probe.
func agyPresenceLocks(context.Context, int) string { return "" }

// agyOpenFiles reads nothing on platforms without an open-file probe: no agy counts as having a conversation open.
func agyOpenFiles(context.Context, int) ([]string, bool) { return nil, true }

// agyPresenceLockState reports only whether the presence file exists so the caller uses the non-locking fallback.
func agyPresenceLockState(path string) agyLockState {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return agyLockMissing
	}
	return agyLockUnknown
}

// agyPresenceLockStates is agyPresenceLockState for each of paths.
func agyPresenceLockStates(paths []string) []agyLockState {
	states := make([]agyLockState, len(paths))
	for i, path := range paths {
		states[i] = agyPresenceLockState(path)
	}
	return states
}
