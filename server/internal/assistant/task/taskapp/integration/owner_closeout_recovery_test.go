package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
)

func TestClosedSourceAcceptsCurrentFollowUpSupervisorAudit(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		parentClosed          bool
		childAlreadyCancelled bool
		missingAssignment     bool
	}{
		{name: "closed_source_accepted", parentClosed: true},
		{name: "open_source_rejected"},
		{name: "closed_source_backfills_missing_audit_after_cancel", parentClosed: true, childAlreadyCancelled: true},
		{name: "missing_assignment_source", parentClosed: true, missingAssignment: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, store := openTerminalTestDB(t)
			now := time.Now().UTC().Truncate(time.Second)
			seedInvestigationParentAndFollowUps(t, database, store, "todo_parent", "finding_synthetic", []string{"todo_child"}, tc.parentClosed, now)
			childRow := db.TodoSupervisionRow{
				TodoID: "todo_child", Supervisor: "follow-up-lead", State: "pending_review",
				DoneWhen: []string{"Inspect the synthetic evidence"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now,
			}
			// The current follow-up supervisor was assigned through an explicit handoff; the source is the same
			// assignment the production route writes, and it is part of the supervisor's identity.
			if !tc.missingAssignment {
				childRow.SupervisorSource = "explicit"
			}
			if err := database.PutTodoSupervision(t.Context(), childRow); err != nil {
				t.Fatal(err)
			}
			d := insertOwnerCancelDecision(t, database, "todo_child", "dec_synthetic", now.Add(time.Second))
			if tc.childAlreadyCancelled {
				if _, err := database.CancelTodo(t.Context(), "todo_child", "Synthetic direct cancellation.", nil, now.Add(2*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			s := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
			raw, _ := json.Marshal(map[string]any{
				"todo_id": "todo_child", "verdict": "cancelled", "owner_cancel_decision_id": d.ID, "note": "Synthetic owner cancellation.",
			})
			res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "follow-up-lead", Arguments: raw})
			auditAllowed := tc.parentClosed && !tc.missingAssignment
			if auditAllowed && res.IsError {
				t.Fatalf("current follow-up supervisor could not audit a closed source: %+v", res)
			}
			if !auditAllowed && !res.IsError {
				t.Fatal("review of a source the caller does not supervise was accepted")
			}
			recorded := readPersistedInvestigation(t, database, "todo_parent").Items[0].OwnerAbandonments["todo_child"].ID
			if auditAllowed {
				if recorded != d.ID {
					t.Fatalf("recorded decision = %q, want %q", recorded, d.ID)
				}
			} else {
				if recorded != "" {
					t.Fatalf("a rejected audit still wrote decision %q", recorded)
				}
				text := ""
				if len(res.Content) > 0 {
					text = res.Content[0].Text
				}
				switch {
				case tc.missingAssignment:
					// The first gate: a supervisor name without its assignment source is not an assignment.
					if !strings.Contains(text, "was not handed out") {
						t.Fatalf("missing assignment source was not refused at the first gate: %+v", res)
					}
				default:
					// The open source belongs to its own supervisor; the follow-up lead may not audit it.
					if !strings.Contains(text, "only the supervisor of source to-do") {
						t.Fatalf("the open source rejection names the source supervisor: %+v", res)
					}
				}
			}
			if tc.childAlreadyCancelled && auditAllowed {
				if rec := deleteTodoHTTP(s, "todo_child"); rec.Code != 200 {
					t.Fatalf("DELETE after backfilled abandonment = %d %s, want 200", rec.Code, rec.Body.String())
				}
			}
		})
	}
}
