package node

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

func quotaProfileScope(agent, dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	return usagequota.ProfileScopeKey(agent, realPath(dir))
}

func runtimeQuotaScope(runtime, launcher string) string {
	return proto.RuntimeQuotaScope(runtime, launcher)
}

func agySignInStamp(tokenPath string) string { return agy.EffectiveSignInStamp(tokenPath, nil) }

// The agy source owns the built-in Antigravity account stamp; the node supplies its GOOS/keychain
// composition seam. Every other runtime keeps the generic scope.
func (n *Node) runtimeQuotaScope(runtime, launcher string) string {
	if n == nil || n.home == "" {
		return runtimeQuotaScope(runtime, launcher)
	}
	return agy.RuntimeQuotaScope(runtime, launcher, n.agyDataRoot(), agySignInStamp)
}

func (n *Node) withRuntimeQuotaScopes(list []proto.Launcher) []proto.Launcher {
	dataRoot := ""
	if n.home != "" {
		dataRoot = n.agyDataRoot()
	}
	agy.StampRuntimeLauncherScopes(list, dataRoot, agySignInStamp)
	return list
}

// setTerminalQuotaScope fills only a profile directory a source knows. A dynamic shell wrapper keeps
// the launcher-scoped path until it identifies its profile. Sources are the family owners, in the old
// switch precedence; each accepts its own agents.
func (n *Node) setTerminalQuotaScope(s *proto.Session) {
	if s.TurnErrorKind != proto.TurnErrorUsageLimit {
		return
	}
	sources := []agentexec.ProfileDirSource{
		claude.NewProfileDirSource(func(id string) string { return n.claudeTranscript(id, false) }),
		codex.NewProfileDirSource(func(id string) string {
			source, ok := n.codexSource(id)
			if !ok {
				return ""
			}
			return source.home
		}),
	}
	for _, source := range sources {
		agent, dir, known := source.ProfileDir(s.SessionID, s.Agent)
		if !known {
			continue
		}
		if scope := quotaProfileScope(agent, dir); scope != "" {
			s.SetQuotaScope(scope)
		}
		return
	}
}
