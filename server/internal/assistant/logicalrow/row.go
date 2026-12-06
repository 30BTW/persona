// Package logicalrow puts a logical conversation's identity on its projected session row: which machine and chat
// the row names, where the conversation runs now, its activity time and its revision, and a placeholder row's time
// when only its last-seen time is known. Pure functions over the row; the assistant's fleet and logical devices call
// them (#24323).
//
//persona:layer library
package logicalrow

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ApplyIdentity applies logical conversation identity, persisted activity timestamp,
// cross-machine execution target, and epoch revision onto a projected session row.
func ApplyIdentity(row *proto.Session, found bool, c *db.LogicalConversation, activeMachine, canonicalActive string, sameMachine bool) {
	if !found {
		*row = proto.Session{Status: proto.StatusOffline, Assistant: true, LogicalPlaceholder: true, UpdatedAt: c.UpdatedAt}
	} else if row.UpdatedAt.IsZero() && !c.UpdatedAt.IsZero() {
		row.UpdatedAt = c.UpdatedAt
	}
	row.MachineID, row.SessionID = c.MachineID, c.SessionID
	if activeMachine != "" && !sameMachine {
		row.SetExecutionMachineID(wireids.MachineID(cmp.Or(canonicalActive, activeMachine)))
	} else {
		row.SetExecutionMachineID("")
	}
	if c.Epoch > 1 {
		row.Rev = c.Revision
	}
}

// ApplySeenFallback fills an offline logical placeholder's zero UpdatedAt from a real
// post-2000 SeenAt timestamp so migrated placeholders do not serialize Go's zero time.
func ApplySeenFallback(row *proto.Session) {
	if row.LogicalPlaceholder && row.UpdatedAt.IsZero() && !row.SeenAt.IsZero() && row.SeenAt.Year() >= 2000 {
		row.UpdatedAt = row.SeenAt
	}
}
