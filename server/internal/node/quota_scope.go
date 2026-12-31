package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// runtimeQuotaScope fills the node's quota scope for a runtime-backed launcher. For the built-in
// Antigravity launcher without an explicit API key override, it folds the active OAuth account stamp
// so switching accounts invalidates stale usage-limit health records on the hub. The account-stamp
// rule itself lives in the agy owner; the node supplies its data root and keychain composition seam.
func (n *Node) runtimeQuotaScope(runtime, launcher string) string {
	if n == nil || n.home == "" {
		return proto.RuntimeQuotaScope(runtime, launcher)
	}
	return agy.RuntimeQuotaScope(runtime, launcher, n.agyDataRoot(), agySignInStamp)
}

// agySignInStamp is the node's keychain/file composition seam for the agy owner.
func agySignInStamp(tokenPath string) string { return agy.EffectiveSignInStamp(tokenPath, nil) }

func (n *Node) withRuntimeQuotaScopes(list []proto.Launcher) []proto.Launcher {
	dataRoot := ""
	if n.home != "" {
		dataRoot = n.agyDataRoot()
	}
	agy.StampRuntimeLauncherScopes(list, dataRoot, agySignInStamp)
	return list
}

// setTerminalQuotaScope binds the family profile-directory sources from node state and leaves the
// precedence and scope rule to the quota owner. A dynamic shell wrapper stays on the launcher-scoped
// path until a source identifies its profile.
func (n *Node) setTerminalQuotaScope(s *proto.Session) {
	sources := []usagequota.ProfileDirSource{
		claude.NewProfileDirSource(func(id string) string { return n.claudeTranscript(id, false) }),
		codex.NewProfileDirSource(func(id string) string {
			source, ok := n.codexSource(id)
			if !ok {
				return ""
			}
			return source.home
		}),
	}
	usagequota.ApplyTerminalQuotaScope(s, sources, realPath)
}
