package settings

import "github.com/nwverse/persona/server/internal/assistant/settings/permissions"

// PrioritizeOwnerRequestsKey is the opt-in persona_settings key that elevates hub-verified owner-requested to-dos.
const PrioritizeOwnerRequestsKey = "assistant.prioritize_owner_requests"

// AutopullIdleAppliedSummary describes the applied autopull_idle_directions change returned to persona_settings callers.
func AutopullIdleAppliedSummary(key string, next bool) string {
	return key + " is " + boolWord(next) + " (active only when " + permissions.OrchestrationPolicyKey + " is " + permissions.OrchestrationAutonomous + " and auto_supervision_mode is all or outcomes)"
}

// AutopullReplenishAppliedSummary describes the applied autopull_replenish_idle_directions change returned to persona_settings callers.
func AutopullReplenishAppliedSummary(key string, next bool, supervisionModeAll, idleKey string) string {
	return key + " is " + boolWord(next) + " (active only when " + permissions.OrchestrationPolicyKey + " is " + permissions.OrchestrationAutonomous + ", auto_supervision_mode is " + supervisionModeAll + ", and " + idleKey + " is true)"
}

// PrioritizeOwnerRequestsAppliedSummary describes the applied prioritize_owner_requests change returned to persona_settings callers.
func PrioritizeOwnerRequestsAppliedSummary(key string, next bool) string {
	return key + " is " + boolWord(next) + " (when true, hub-verified owner-requested to-dos without an explicit owner priority override sort ahead of non-owner items across ready backlog hints, autopull, competing dispatch/retry queues, and priority-ordered views while honoring dependencies, due constraints, and admission limits)"
}

func boolWord(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
