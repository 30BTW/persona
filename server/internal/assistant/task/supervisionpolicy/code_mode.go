package supervisionpolicy

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// codeModeGuidanceAllowed mirrors the full assistant catalog boundary for the
// system-layer reminder. A worker's policy is supplied by its own tool catalog.
func (s *Component) codeModeGuidanceAllowed(ctx context.Context, machine, id string, p map[string]any, role assistantwire.SupervisionRole) bool {
	if p["guest"] != nil || p["visitor"] == true || p["task_execution"] == true || role == assistantwire.SupervisionRoleBackground {
		return false
	}
	if toolSet, _ := p["tool_set"].(string); toolSet != "" {
		return false
	}
	if id == "" {
		origin, _ := p["origin"].(string)
		return exttools.CodeModeOriginAllowed(origin)
	}
	c, known := s.host.Session(ctx, machine, id)
	if known && (!c.Assistant || RuntimeLacks(c) || !exttools.CodeModeOriginAllowed(c.Origin)) || !known && role == assistantwire.SupervisionRoleNone {
		return false
	}
	guest, err := s.host.GuestOf(ctx, machine, id)
	if err != nil || guest || s.host.RunsScheduledTask(ctx, id) {
		return false
	}
	origin, _, _, _, err := s.host.ConversationOriginOf(ctx, machine, id)
	return err == nil && exttools.CodeModeOriginAllowed(origin)
}
