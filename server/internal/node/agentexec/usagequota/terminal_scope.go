package usagequota

import "github.com/nwverse/persona/server/internal/proto"

// ProfileDirSource is the narrow family-owner port a profile directory can be
// resolved from. The node root binds the Claude and Codex sources; the quota
// owner owns precedence and the scope rule.
type ProfileDirSource interface {
	ProfileDir(sessionID, agent string) (agentKey, dir string, known bool)
}

// ApplyTerminalQuotaScope fills only the quota scope a profile directory source
// knows for a terminal usage-limit error. Sources are the family owners in the
// old switch precedence (Claude, then Codex); each accepts its own agents. The
// first source that knows the session owns the decision; an unresolvable
// directory leaves the launcher-scoped scope.
func ApplyTerminalQuotaScope(session *proto.Session, sources []ProfileDirSource, resolvePath func(string) string) {
	if session.TurnErrorKind != proto.TurnErrorUsageLimit {
		return
	}
	for _, source := range sources {
		agent, dir, known := source.ProfileDir(session.SessionID, session.Agent)
		if !known {
			continue
		}
		if scope := ProfileScopeForDir(agent, dir, resolvePath); scope != "" {
			session.SetQuotaScope(scope)
		}
		return
	}
}
