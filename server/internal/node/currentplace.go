package node

import (
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// currentCwdForRow resolves the directory a live pane agent is working in NOW (#26986). The transcript's latest cwd
// wins: Claude Code writes the shell's directory after every Bash `cd`, including a cd inside a persistent subshell
// whose foreground process cwd (a.ForegroundCwd) does not move. That cached meta cwd already applies the #2368
// assistant/health-directory rollback. The pane/agent foreground cwd is the fallback for engines without a readable
// transcript cwd. "" when neither says anything new; fillCurrentGitPlace then no-ops against the start cwd.
func (n *Node) currentCwdForRow(s *proto.Session, a host.Agent, pass *codexListPass) string {
	if s == nil || s.Assistant {
		return ""
	}
	if p := n.transcriptPathIn(s.SessionID, pass); p != "" {
		if st, err := pass.stat(p); err == nil {
			if cwd := n.meta(p, st).cwd; cwd != "" {
				return cwd
			}
		}
	}
	return a.ForegroundCwd
}
