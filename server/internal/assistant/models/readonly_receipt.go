package models

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// EchoTask labels the access a planned task's Agent starts with, for a receipt that can be written before the start
// settles it (dispatchcap.EchoReadonly). A read-only pipeline has no launch yet and each stage settles its own, so its
// label names no mode.
func (c *Component) EchoTask(ctx context.Context, r *assistantwire.ResolvedLaunchWire, permission string, readonly, kept bool) string {
	if r == nil && readonly {
		return dispatchcap.Echo("readonly", "")
	}
	if r == nil || r.Capability != "readonly" {
		return dispatchcap.EchoTask(r, permission)
	}
	m, _ := c.host.Device(ctx, string(r.Machine))
	fit := c.StartAgentForResolved(ctx, *r)
	guarded := dispatchcap.GuardedMode(r.Runtime, fit.PermissionModes, AgentStartHost(m, r.Host) != "")
	return dispatchcap.EchoReadonly(*r, fit, permission, kept, guarded)
}
