package fleetinventory

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// LookupRow prefers the current public logical row, including a placeholder or a recent start.
// A private segment also looks absent there, so it must never reappear from an older record.
func LookupRow(ctx context.Context, machine, sid string,
	read func(string, string) (proto.Session, bool, error),
	archive func(context.Context, string, string) (proto.Session, bool, error),
	logical func(context.Context, string, string) (*db.LogicalConversation, error),
	offline func() []proto.Session,
	listed func(proto.Session) (proto.Session, bool, error),
	decorateArchive func(context.Context, string, proto.Session) proto.Session,
) (proto.Session, bool, error) {
	row, live, err := read(machine, sid)
	if err != nil {
		return proto.Session{}, false, err
	}
	var fromArchive bool
	if !live {
		var found bool
		row, found, err = archive(ctx, machine, sid)
		if err != nil {
			return proto.Session{}, false, err
		}
		// Restored Agents can also outlive the node's inventory window.
		fromArchive = found && !row.Assistant
		if !fromArchive {
			found = false
			for _, candidate := range offline() {
				if candidate.SessionID == sid && (!candidate.Archived || candidate.Assistant) {
					row, found = candidate, true
					break
				}
			}
		}
		if !found {
			return proto.Session{}, false, nil
		}
	}
	if row.SessionID != sid || row.IsDeleted() {
		return proto.Session{}, false, nil
	}
	if !live {
		if c, err := logical(ctx, machine, sid); err != nil || c != nil {
			return proto.Session{}, false, err
		}
		if fromArchive {
			return decorateArchive(ctx, machine, row), true, nil
		}
	}
	return listed(row)
}
