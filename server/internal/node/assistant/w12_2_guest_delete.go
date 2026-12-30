// Wave 12-2 guest room deletion: validates and removes a meeting room's
// directory, transcript and runtime/process claims. The node root keeps the
// Node methods, the root reply map and all process/registry access behind
// W122GuestDeleteDeps.
package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// guestRevoker is the single state deletion entry the guest cores use to
// revoke a session; the node state itself owns the tombstone and its ordering.
type guestRevoker interface {
	RevokeGuest(id, kind, cwd string)
}

// W122GuestDeleteDeps is the node state and process surface room deletion uses.
type W122GuestDeleteDeps interface {
	AwaitStateLoaded(ctx context.Context) error
	ValidID(id string) bool
	RuntimeSessionID(id string) bool
	AssistantDirOf(rel string) string
	TranscriptPath(id string) string
	// GuestDeleteState returns the row cwd, whether it is a room and whether
	// the session is known to state.
	GuestDeleteState(id string) (cwd string, room, known bool)
	RuntimeListedInfo(id string) (cwd string, hasRow, hasBelongs bool)
	CancelAssistantRecovery(id string)
	RevokeRuntimeGuestStart(ctx context.Context, id string)
	// StopRoomProcess stops a local room process and reports whether it is
	// still running.
	StopRoomProcess(id string) bool
}

// W122GuestDeleteRoom removes one meeting room and its files.
func W122GuestDeleteRoom(d W122GuestDeleteDeps, rows guestRevoker,
	revokedInfo func(id string) (kind, cwd string, revoked bool), ctx context.Context, params json.RawMessage) error {
	if err := d.AwaitStateLoaded(ctx); err != nil {
		return err
	}
	rawDir, sessionID, err := nodekit.ParseGuestDelete(params, W122GuestMeetingRoomDir, d.ValidID, d.RuntimeSessionID)
	if err != nil {
		return err
	}
	dir := d.AssistantDirOf(rawDir)
	isRuntime := d.RuntimeSessionID(sessionID)
	transcript := ""
	if !isRuntime {
		transcript = d.TranscriptPath(sessionID)
	}
	stCwd, stRoom, known := d.GuestDeleteState(sessionID)
	revokedInfoForRoom := func() (string, string, bool) { return revokedInfo(sessionID) }
	listedInfo := func() (string, bool, bool) { return d.RuntimeListedInfo(sessionID) }
	listedMatched, listedRowCwd, revokedMatched, err := nodekit.CheckGuestDeleteRoom(
		dir, execassistant.GuestMeeting, transcript, W122GuestClaudeProjectName(dir), isRuntime, known, stRoom, stCwd,
		revokedInfoForRoom, listedInfo, W122GuestFoldPath)
	if err != nil {
		return err
	}
	// Claude Code writes its last lines into the transcript as it exits; the
	// file removed before then came back with the owner's last question (#4665).
	d.CancelAssistantRecovery(sessionID)
	if isRuntime {
		if known || listedMatched || revokedMatched {
			rows.RevokeGuest(sessionID, execassistant.GuestMeeting, cmp.Or(stCwd, listedRowCwd, dir))
			d.RevokeRuntimeGuestStart(context.Background(), sessionID)
		}
	} else {
		if d.StopRoomProcess(sessionID) {
			return errors.New("the room's process is still running")
		}
		if err := nodekit.RemoveClaudeTranscriptFiles(transcript, sessionID); err != nil {
			return err
		}
	}
	return os.RemoveAll(dir)
}
