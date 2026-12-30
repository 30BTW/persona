package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// Fits: p, no older than maxAge, can go on as the process of the conversation that needs need, as if it had been started
// for it now.
func (p *Process) Fits(need agentexec.SpareNeed, maxAge time.Duration) bool {
	s := p.StartedWith()
	if !p.Alive() || time.Since(s.Born) > maxAge || s.Launcher != need.Launcher || s.Cwd != need.Cwd || !p.MadeFor(need.Fingerprint) ||
		ToolSearchStale(s.Agent, s.ToolSearchOff, need.ToolSearchRefused) || p.CurrentCategories() != need.Categories {
		return false
	}
	switch s.Agent {
	case "claude":
		return s.WritePolicy.Equal(need.WritePolicy) && need.SameProfile && s.MCPRevision == need.MCPRevision && !p.NoAskStale()
	case "codex":
		return s.WritePolicy.Equal(need.WritePolicy)
	}
	return true
}
