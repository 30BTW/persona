package assistant

import "github.com/nwverse/persona/server/internal/proto"

// The manager's saved origin also restores membership for sides made before nodes persisted SideOf.
func restoreAsideParent(row *proto.Session) {
	if row.Assistant && row.Origin == OriginAside && row.OriginRef != "" && row.OriginRef != row.SessionID && row.ParentAgentID() == "" {
		row.SetParentAgentID(row.OriginRef)
	}
}
