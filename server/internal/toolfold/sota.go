package toolfold

import (
	"slices"
)

// MainSOTABudget caps the main conversation's initial declarations, including meta-tools.
const MainSOTABudget = 20_000

// DeclarationOverhead accounts for the per-function declaration overhead measured by the Antigravity adapter.
const DeclarationOverhead = 256

// DispatchTool and AdvancedSendTool inherit the authority of the operations they adapt.
const (
	DispatchTool     = "task_dispatch"
	AdvancedSendTool = "agent_send_advanced"
)

var sotaCore = []string{
	"ask_user", "notify_user", DispatchTool, "agent_send", "agent_read", "agents_list",
	"task_list", "task_get", "task_create", "task_update", "kb_search", "kb_get",
	"conversations_list", "conversation_read", "conversation_send", "interaction_answer", "schedule_followup", "list_followups", "supervision_finish",
}

// SOTACore returns the main surface's direct-connect tools in admission priority order.
func SOTACore() []string { return slices.Clone(sotaCore) }

// SOTABudget caps the main design budget by a positive limit declared by the client.
func SOTABudget(clientBytes int) int {
	if clientBytes > 0 {
		return min(clientBytes, MainSOTABudget)
	}
	return MainSOTABudget
}

// WeightedDefinitionBytes measures the model-facing name, description and portable input schema, plus declaration overhead.
// JSON's optional HTML escaping makes this a conservative upper bound for clients using JSON.stringify.
func WeightedDefinitionBytes(name, description string, schema []byte) int {
	return DefinitionBytes(name, description, schema) + DeclarationOverhead
}

// SOTAAuthority identifies the existing operation whose visibility and execution guards own an adapter.
func SOTAAuthority(name string) string {
	switch name {
	case DispatchTool:
		return "task_plan"
	case AdvancedSendTool:
		return "agent_send"
	default:
		return name
	}
}

// SOTASensitivityOf applies the stricter class of an adapter and its parent.
func SOTASensitivityOf(name string, declared func(string) Sensitivity) Sensitivity {
	own := SensitivityOf(name, declared)
	if parent := SOTAAuthority(name); parent != name {
		if inherited := SensitivityOf(parent, declared); inherited.Level() > own.Level() {
			return inherited
		}
	}
	return own
}
