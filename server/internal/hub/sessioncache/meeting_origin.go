package sessioncache

import (
	"path"

	"github.com/nwverse/persona/server/internal/proto"
)

// MeetingOrigin is the Origin the assistant manager sets on a meeting room conversation
// (assistant.OriginMeeting). The Hub reads this wire value; meeting rooms are no longer recognized by directory
// name outside the legacy read-in conversion below.
const MeetingOrigin = "meeting"

// IsMeetingRoomCwd reports whether cwd is a meeting room conversation's working directory
// (<state dir>/guest-meeting/<id>).
//
// Legacy compatibility only: managers older than the change that sets Origin (#43921, 2026-12-27) and long-lived
// rooms created before it report the room without Origin. NormalizeLegacyOrigin converts such a row once when the
// session list is read in; all later classification reads Origin. This rule can be removed once every supported
// manager sets Origin and no reported room row lacks it (the Hub stores no session rows of its own).
func IsMeetingRoomCwd(cwd string) bool {
	if cwd == "" {
		return false
	}
	clean := path.Clean(path.Clean(cwd))
	parent := path.Base(path.Dir(clean))
	if parent != "guest-meeting" {
		return false
	}
	name := path.Base(clean)
	return name != "" && name != "." && name != "/"
}

// NormalizeLegacyOrigin fills the meeting Origin for a legacy meeting-room row reported without one. An explicit
// Origin always wins. It is the single read-in conversion the Hub applies to session rows.
func NormalizeLegacyOrigin(session proto.Session) proto.Session {
	if session.Origin == "" && IsMeetingRoomCwd(session.Cwd) {
		session.Origin = MeetingOrigin
	}
	return session
}

// NormalizeLegacyOrigins converts a whole session list at the ingestion boundary and returns it.
func NormalizeLegacyOrigins(list []proto.Session) []proto.Session {
	for i := range list {
		list[i] = NormalizeLegacyOrigin(list[i])
	}
	return list
}
