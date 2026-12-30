package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
)

func acceptOwnerDecisionArgs(todoID, whyOwner string) map[string]any {
	return map[string]any{
		"todo_id": todoID, "verdict": "needs_user", "why_owner": whyOwner,
		"headline": "Accept the final visual result?", "reason": "Accept the final visual result?",
		"prior_decision": "none", "new_context": "The finished result needs the owner's own acceptance.",
		"recommend": "Accept", "cost_of_waiting": "The task stays waiting for owner acceptance.",
		"options": []map[string]string{
			{"label": "Accept", "leads_to": "Owner accepts the final result"},
			{"label": "Request changes", "leads_to": "Send the result back for changes"},
		},
	}
}

func TestAutonomousAcceptanceDecisionPushesInsteadOfBriefingHold(t *testing.T) {
	for _, tc := range []struct {
		name     string
		whyOwner string
		held     bool
	}{
		{"acceptance owner check is pushed", "acceptance", false},
		{"priority remains held for briefing", "priority", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newDateParkService(t, permissions.OrchestrationAutonomous, dateParkTodo{id: "t_accept", supervisor: "main-chat"})
			raw, err := json.Marshal(acceptOwnerDecisionArgs("t_accept", tc.whyOwner))
			if err != nil {
				t.Fatal(err)
			}
			res := svc.Tool(t.Context(), assistant.ToolCall{
				MachineID: "dev-box", SessionID: "main-chat", Name: "task_review", Arguments: raw,
			})
			if res.IsError {
				t.Fatalf("task_review needs_user failed: %+v", res.Content)
			}
			out := ""
			if len(res.Content) > 0 {
				out = res.Content[0].Text
			}
			gotHeld := strings.Contains(out, "its decision can wait (can_wait)")
			if gotHeld != tc.held {
				t.Fatalf("why_owner=%s held=%v, want %v: %s", tc.whyOwner, gotHeld, tc.held, out)
			}
		})
	}
}
