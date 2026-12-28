package claude

import (
	"errors"
	"os"

	"github.com/nwverse/persona/server/internal/proto"
)

// EscStops says whether Esc, pressed as "stop", still stops something in a Claude Code whose status is status. One whose
// turn is running or whose screen waits on a dialog takes it. Idle or done alone is not enough: the host can be stale
// through a long, quiet tool call, so the transcript must also have no open turn. Unknown keeps the old Esc behavior
// rather than suppressing a turn whose state cannot be proved (#10827). dialog and openTurn are only asked at rest.
func EscStops(status string, dialog func() bool, openTurn func() (bool, error)) bool {
	switch status {
	case proto.StatusWorking, proto.StatusBlocked, proto.StatusUnknown:
		return true
	case proto.StatusIdle, proto.StatusDone:
	default:
		return false
	}
	if dialog() {
		return true
	}
	open, err := openTurn()
	if err != nil {
		// Absence is an empty conversation, not an open turn. Any other failure is uncertainty: retain Esc rather than
		// claiming rest without being able to read the evidence.
		return !errors.Is(err, os.ErrNotExist)
	}
	return open
}

// EscStopsOutside is the tmux form of EscStops. Claude's own status file is direct evidence of busy/waiting versus
// idle/shell; an unrecognized status keeps the old Esc behavior. A dialog on an otherwise resting pane still takes Esc.
func EscStopsOutside(status string, dialog func() bool) bool {
	return status != "idle" && status != "shell" || dialog()
}
