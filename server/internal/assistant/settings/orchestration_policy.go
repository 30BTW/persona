package settings

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// OrchestrationPolicyKey is the persona_settings key for the assistant's task orchestration policy.
	OrchestrationPolicyKey = "assistant.orchestration_policy"
	// PrioritizeOwnerRequestsKey is the opt-in persona_settings key that elevates hub-verified owner-requested to-dos.
	PrioritizeOwnerRequestsKey = "assistant.prioritize_owner_requests"

	// OrchestrationGuided is the conservative default tier preserving step-by-step workflow guidance.
	OrchestrationGuided = "guided"
	// OrchestrationModelLed is the balanced tier preserving existing Model-Led v2 behavior.
	OrchestrationModelLed = "model_led"
	// OrchestrationAutonomous is the opt-in full-autonomy tier requiring explicit owner confirmation via Settings REST.
	OrchestrationAutonomous = "autonomous"

	// CodeAutonomousConfirmRequired is the stable HTTP 400 error code when escalating to autonomous without explicit confirmation.
	CodeAutonomousConfirmRequired = "autonomous_confirmation_required"
)

// ValidOrchestrationPolicy reports whether policy is one of guided, model_led, or autonomous.
func ValidOrchestrationPolicy(policy string) bool {
	switch policy {
	case OrchestrationGuided, OrchestrationModelLed, OrchestrationAutonomous:
		return true
	default:
		return false
	}
}

// NormalizeOrchestrationPolicy resolves any saved policy string to a known tier, failing safe to guided.
func NormalizeOrchestrationPolicy(policy string) string {
	switch policy {
	case OrchestrationAutonomous:
		return OrchestrationAutonomous
	case OrchestrationModelLed:
		return OrchestrationModelLed
	default:
		return OrchestrationGuided
	}
}

// UsesModelLedOrchestration reports whether policy uses Model-Led principles and ceremony softening
// (both model_led and autonomous inherit Model-Led v2 orchestration semantics).
func UsesModelLedOrchestration(policy string) bool {
	switch NormalizeOrchestrationPolicy(policy) {
	case OrchestrationModelLed, OrchestrationAutonomous:
		return true
	default:
		return false
	}
}

// IsAutonomousOrchestration reports whether policy is explicitly set to the opt-in autonomous tier.
func IsAutonomousOrchestration(policy string) bool {
	return NormalizeOrchestrationPolicy(policy) == OrchestrationAutonomous
}

// ValidateOrchestrationPolicyHTTP parses orchestration_policy on PUT/PATCH /api/v1/assistant and enforces
// explicit owner confirmation (confirm_autonomous=true) whenever writing autonomous.
// Downgrades to model_led or guided succeed immediately without confirmation.
func ValidateOrchestrationPolicyHTTP(raw json.RawMessage, confirmAutonomous *bool, out *string) (string, error) {
	if raw == nil {
		return "", nil
	}
	var policy string
	if err := json.Unmarshal(raw, &policy); err != nil || !ValidOrchestrationPolicy(policy) {
		return "", i18n.Err("assistant-profile.bad_orchestration_policy")
	}
	if policy == OrchestrationAutonomous && (confirmAutonomous == nil || !*confirmAutonomous) {
		return CodeAutonomousConfirmRequired, i18n.Err("assistant-profile.autonomous_confirmation_required")
	}
	*out = policy
	return "", nil
}

// ValidateOrchestrationPolicyToolWrite parses orchestration_policy writes coming from AI/MCP tools
// (persona_settings single set and batch). It unconditionally blocks escalating to autonomous so
// no AI or MCP tool — including an assistant already in autonomous mode — can self-escalate.
func ValidateOrchestrationPolicyToolWrite(raw json.RawMessage) (string, error) {
	var policy string
	if err := json.Unmarshal(raw, &policy); err != nil || !ValidOrchestrationPolicy(policy) {
		return "", i18n.Err("assistant-profile.bad_orchestration_policy")
	}
	if policy == OrchestrationAutonomous {
		return "", i18n.Err("assistant-profile.autonomous_owner_settings_only")
	}
	return policy, nil
}

// OrchestrationPolicyCardText formats the owner confirmation card text for a persona_settings tier switch.
func OrchestrationPolicyCardText(l i18n.Lang, before, after string) string {
	return i18n.T(l, "assistant-settings_tool.change_orchestration_policy", i18n.Args{"before": before, "after": after})
}

// OrchestrationPolicyAppliedSummary describes the applied tier change returned to persona_settings callers.
func OrchestrationPolicyAppliedSummary(policy string) string {
	return OrchestrationPolicyKey + " is " + policy + " for new supervision turns and task checks"
}

// AutopullIdleAppliedSummary describes the applied autopull_idle_directions change returned to persona_settings callers.
func AutopullIdleAppliedSummary(key string, next bool) string {
	return key + " is " + boolWord(next) + " (active only when " + OrchestrationPolicyKey + " is " + OrchestrationModelLed + " or " + OrchestrationAutonomous + " and auto_supervision_mode is all or outcomes)"
}

// AutopullReplenishAppliedSummary describes the applied autopull_replenish_idle_directions change returned to persona_settings callers.
func AutopullReplenishAppliedSummary(key string, next bool, supervisionModeAll, idleKey string) string {
	return key + " is " + boolWord(next) + " (active only when " + OrchestrationPolicyKey + " is " + OrchestrationModelLed + " or " + OrchestrationAutonomous + ", auto_supervision_mode is " + supervisionModeAll + ", and " + idleKey + " is true)"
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
