package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *CodexConn) ModelsListed(models map[string]agentexec.CodexModelEfforts) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.models = map[string]agentexec.CodexModelEfforts{}
	for name, m := range models {
		c.models[name] = ownEfforts(m)
	}
}

// ownEfforts is m with lists of its own.
func ownEfforts(m agentexec.CodexModelEfforts) agentexec.CodexModelEfforts {
	m.Levels, m.Tiers = slices.Clone(m.Levels), slices.Clone(m.Tiers)
	return m
}

// Speed is what c says of its speed on the model of a row: p's own, the thread's, or shown. control: its permissions can be changed.
func (c *CodexConn) Speed(procModel, shown string) (permissions codex.ThreadPermissions, control bool, tier string, model agentexec.CodexModelEfforts, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	model, known = c.models[CodexSpeedModel(procModel, c.speedModel, shown)]
	return c.permissions, c.permissions.Supported() && c.permissions.Mode() != "" && !c.closed, c.serviceTier, ownEfforts(model), known
}

// SpeedChoice is what a change of speed on model starts from: model "" is p's own or the thread's.
func (c *CodexConn) SpeedChoice(procModel, model string) (thread, on string, revision uint64, tiers []proto.ServiceTier) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if model == "" {
		model = CodexSpeedModel(procModel, c.speedModel, "")
	}
	return c.threadID, model, c.serviceTierRevision, slices.Clone(c.models[model].Tiers)
}

// SpeedChanged notes tier as confirmed, unless the app-server told a newer one since revision.
func (c *CodexConn) SpeedChanged(tier string, revision uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ShouldCommitCodexServiceTier(c.serviceTierRevision, revision) {
		c.serviceTier = tier
		c.serviceTierRevision++
	}
}
