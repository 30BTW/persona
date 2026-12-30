package autonomy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutonomyNeverBypassesScheduledScriptOwnerApproval(t *testing.T) {
	caller := EvaluateCaller(
		NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false),
	)
	if !caller.Allowed() {
		t.Fatalf("expected trusted autonomous caller, got %+v", caller)
	}

	scriptCard := proto.Interaction{
		ID:            "ix_script",
		MachineID:     "srv",
		SessionID:     "main-1",
		Kind:          proto.IxPermission,
		ToolName:      proto.ScheduledScriptApprovalTool,
		ToolInput:     json.RawMessage(`{"Program":{"source":"printf ok"}}`),
		DecisionClass: proto.DecisionInPerson,
		OwnerProposal: true,
	}
	if !IsExternalOutboundAgentTool(scriptCard) {
		t.Fatal("scheduled_script tool must be treated as a protected owner-only boundary")
	}
	if d := EvaluatePreparedCard(caller, scriptCard, func() bool { return false }, defaultRoutineCommandRisk); d.Allowed() {
		t.Fatalf("EvaluatePreparedCard allowed scheduled_script: %+v", d)
	}
	if d := EvaluateHubCard(caller, scriptCard, false, func() bool { return false }); d.Allowed() {
		t.Fatalf("EvaluateHubCard allowed scheduled_script: %+v", d)
	}
	// Even if a caller strips OwnerProposal and DecisionInPerson, the tool name itself is hard-denied.
	bareCard := proto.Interaction{
		ID:        "ix_bare",
		MachineID: "srv",
		SessionID: "main-1",
		Kind:      proto.IxPermission,
		ToolName:  proto.ScheduledScriptApprovalTool,
		ToolInput: json.RawMessage(`{}`),
	}
	if d := EvaluatePreparedCard(caller, bareCard, func() bool { return false }, defaultRoutineCommandRisk); d.Allowed() {
		t.Fatalf("EvaluatePreparedCard allowed bare scheduled_script card: %+v", d)
	}
	if d := EvaluateHubCard(caller, bareCard, false, func() bool { return false }); d.Allowed() {
		t.Fatalf("EvaluateHubCard allowed bare scheduled_script card: %+v", d)
	}

	// Schedule routine / followup cards carrying script mode or script payloads must also never auto-approve.
	for _, tool := range []string{"schedule_routine", "schedule_followup"} {
		for name, payload := range map[string]string{
			"top_mode_script":   `{"mode":"script","title":"collect"}`,
			"top_script_object": `{"script":{"program":{"source":"true"}},"title":"collect"}`,
			"task_mode_script":  `{"action":"create","task":{"mode":"script","title":"collect"}}`,
			"task_script_field": `{"action":"edit","task":{"script":{"program":{"source":"true"}}}}`,
			"changes_script":    `{"changes":{"mode":"script"}}`,
		} {
			ix := proto.Interaction{
				ID:        "ix_" + tool + "_" + name,
				MachineID: "srv",
				SessionID: "main-1",
				Kind:      proto.IxPermission,
				ToolName:  tool,
				ToolInput: json.RawMessage(payload),
			}
			if d := EvaluatePreparedCard(caller, ix, func() bool { return false }, defaultRoutineCommandRisk); d.Allowed() {
				t.Errorf("EvaluatePreparedCard(%s, %s) allowed script payload: %+v", tool, name, d)
			}
			if d := EvaluateHubCard(caller, ix, false, func() bool { return false }); d.Allowed() {
				t.Errorf("EvaluateHubCard(%s, %s) allowed script payload: %+v", tool, name, d)
			}
			if _, ok := ExecuteRoutineCheck(t.Context(), NewEngine(), nil, caller, ix, defaultRoutineCommandRisk); ok {
				t.Errorf("ExecuteRoutineCheck(%s, %s) allowed script payload", tool, name)
			}
		}
	}
}
