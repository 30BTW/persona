package cardpolicy

import "slices"

// The scopes of the setting for whose Agents' cards go to a supervisor first.
const (
	SupervisionOff        = "off"
	SupervisionMainOnly   = "main_only"
	SupervisionSupervised = "supervised"
	SupervisionAll        = "all"
)

// SupervisionScopes lists them in picker order.
func SupervisionScopes() []string {
	return []string{SupervisionOff, SupervisionMainOnly, SupervisionSupervised, SupervisionAll}
}

// SupervisionScope is the scope in force: an explicit valid one wins; otherwise the older switch "Agents' cards to me",
// when on, means "off", and an untouched profile has "main_only".
func SupervisionScope(scope string, toOwner *bool) string {
	switch {
	case slices.Contains(SupervisionScopes(), scope):
		return scope
	case toOwner != nil && *toOwner:
		return SupervisionOff
	}
	return SupervisionMainOnly
}

// EffectiveSupervisionScope returns the ordinary-Agent card supervision scope in effect for routing.
// When automatic supervision messages are off, no supervisor is automatically woken to review ordinary Agents'
// cards, so routing behaves as SupervisionOff while the stored setting stays unchanged.
func EffectiveSupervisionScope(scope string, toOwner *bool, autoSupervisionOn bool) string {
	if !autoSupervisionOn {
		return SupervisionOff
	}
	return SupervisionScope(scope, toOwner)
}

// ProtectedInternalCardSource reports whether src belongs to an internal approval or device-control card whose
// independent reviewer is part of its safety boundary and must not be bypassed for ordinary-Agent owner routing.
func ProtectedInternalCardSource(src string) bool {
	switch src {
	case "confirm_outbound", "extension_approval", "tool_permission", "device_control":
		return true
	default:
		return false
	}
}

// IsNonOwnerAgentCardSource reports whether src is an ordinary Agent card source that would otherwise route to a
// supervisor and count as category 0 if pushed to the owner directly.
func IsNonOwnerAgentCardSource(src string) bool {
	return src == "agent_permission" || src == "agent_question" || src == "agent_plan"
}
