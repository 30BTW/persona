package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyFindingsStore adds Done handling to dispositionTestStore so todo_complete
// and PATCH /api/v1/todos/{id} persist closure without Postgres.
type legacyFindingsStore struct {
	*dispositionTestStore
}

func (s *legacyFindingsStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	row, err := s.dispositionTestStore.EditTodo(ctx, id, e, updatedAt)
	if err != nil {
		return nil, err
	}
	if e.Done != nil {
		s.mu.Lock()
		cur := s.todos[id]
		if *e.Done {
			at := updatedAt
			cur.DoneAt = &at
			cur.DoneBy = ""
		} else {
			cur.DoneAt = nil
			cur.DoneBy = ""
		}
		s.todos[id] = cur
		cp := cur
		s.mu.Unlock()
		return &cp, nil
	}
	return row, nil
}

func newLegacyFindingsFixture(t *testing.T) (*dispositionFixture, *legacyFindingsStore) {
	t.Helper()
	store := &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()}
	fx := newDispositionFixture(t)
	fx.s = assistant.New(assistant.Options{
		Hub:   fx.hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
	})
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv1",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	return fx, store
}

func seedLegacyInvestigationTodo(t *testing.T, fx *dispositionFixture, store *legacyFindingsStore, id string, round int, rawFindings string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.CreateTodo(t.Context(), db.TodoRow{
		ID:        id,
		Title:     "Task " + id,
		Origin:    "conv1",
		ItemType:  db.ItemTypeTask,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{
		TodoID:                id,
		Supervisor:            "conv1",
		State:                 "pending_review",
		Round:                 round,
		Reviews:               json.RawMessage(`[]`),
		InvestigationFindings: json.RawMessage(rawFindings),
		UpdatedAt:             now,
	}); err != nil {
		t.Fatal(err)
	}
}

func patchTodoDone(t *testing.T, s *assistant.Service, id string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/v1/todos/"+id, strings.NewReader(`{"done":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestLegacyZeroInvestigationFindingsCloseAndRead(t *testing.T) {
	legacyJSON := `{"version":0,"round":0,"items":null}`
	withRejectionsJSON := `{"version":0,"round":0,"items":null,"closeout_rejections":{"count":2,"last_reason":"Review the current investigation findings before parking or closing this task.","last_at":"2026-12-19T10:00:00Z"}}`

	t.Run("task_review_accepted_and_read_semantics", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
		}{
			{"plain_zero", legacyJSON},
			{"with_closeout_rejections", withRejectionsJSON},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fx, store := newLegacyFindingsFixture(t)
				id := "todo_" + tc.name
				seedLegacyInvestigationTodo(t, fx, store, id, 0, tc.raw)

				got := fx.tool("conv1", "todo_get", map[string]any{"id": id})
				if got.IsError {
					t.Fatalf("todo_get failed: %+v", got)
				}
				if strings.Contains(got.Content[0].Text, "investigation_findings:") {
					t.Fatalf("todo_get leaked legacy empty investigation_findings:\n%s", got.Content[0].Text)
				}

				readFindings := fx.tool("conv1", "task_review", map[string]any{"todo_id": id, "verdict": "findings"})
				if readFindings.IsError || readFindings.Content[0].Text != "This task has no investigation findings report." {
					t.Fatalf("findings read = %+v", readFindings)
				}

				reviewZero := fx.tool("conv1", "task_review", map[string]any{
					"todo_id":         id,
					"verdict":         "findings",
					"findings_review": map[string]any{"version": 0},
				})
				if !reviewZero.IsError || !strings.Contains(reviewZero.Content[0].Text, "this task has no investigation findings report to review") {
					t.Fatalf("findings review v0 = %+v", reviewZero)
				}
				if tc.name == "plain_zero" {
					rows, err := store.ListTodoSupervision(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range rows {
						if r.TodoID == id && strings.Contains(string(r.InvestigationFindings), "closeout_rejections") {
							t.Fatalf("findings review v0 unexpectedly wrote closeout_rejections: %s", r.InvestigationFindings)
						}
					}
				}

				accept := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "accepted",
					"note":    "Verified legacy completed task.",
				})
				if accept.IsError {
					t.Fatalf("task_review accepted failed: %+v", accept)
				}
				row, err := store.GetTodo(t.Context(), id)
				if err != nil || row.DoneAt == nil {
					t.Fatalf("expected closed todo, got row=%+v err=%v", row, err)
				}
			})
		}
	})

	t.Run("todo_complete_and_http_patch_close_legacy_zero", func(t *testing.T) {
		fx, store := newLegacyFindingsFixture(t)
		seedLegacyInvestigationTodo(t, fx, store, "todo_complete_legacy", 2, legacyJSON)
		seedLegacyInvestigationTodo(t, fx, store, "todo_patch_legacy", 0, legacyJSON)

		res := fx.tool("conv1", "todo_complete", map[string]any{"id": "todo_complete_legacy"})
		if res.IsError || !strings.Contains(res.Content[0].Text, "Completed:") {
			t.Fatalf("todo_complete failed: %+v", res)
		}
		row, err := store.GetTodo(t.Context(), "todo_complete_legacy")
		if err != nil || row.DoneAt == nil {
			t.Fatalf("todo_complete did not persist DoneAt: row=%+v err=%v", row, err)
		}

		status, body := patchTodoDone(t, fx.s, "todo_patch_legacy")
		if status != http.StatusOK {
			t.Fatalf("PATCH done=true status=%d body=%s", status, body)
		}
		patched, err := store.GetTodo(t.Context(), "todo_patch_legacy")
		if err != nil || patched.DoneAt == nil {
			t.Fatalf("PATCH done=true did not persist DoneAt: row=%+v err=%v", patched, err)
		}
	})

	t.Run("real_and_partial_reports_stay_fail_closed", func(t *testing.T) {
		reportedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
		itemJSON := `[{"id":"f1","summary":"Real finding","next":"Fix real finding","source":"log:1"}]`
		cases := []struct {
			name        string
			raw         string
			wantBlocked bool
			wantSubstr  string
		}{
			{"v1_unconfirmed_items", `{"version":1,"confirmed":0,"round":0,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":` + itemJSON + `}`, true, "Review the current investigation"},
			{"v1_confirmed_undisposed_items", `{"version":1,"confirmed":1,"round":0,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":` + itemJSON + `}`, true, "f1"},
			{"v1_stale_empty", `{"version":1,"confirmed":1,"round":0,"stale":true,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":[]}`, true, "Review the current investigation"},
			{"v1_current_empty", `{"version":1,"confirmed":1,"round":0,"reported_at":"` + reportedAt + `","worker":{"machine_id":"box","session_id":"w1"},"items":[]}`, false, ""},
			{"v0_with_reported_at", `{"version":0,"round":0,"reported_at":"` + reportedAt + `","items":null}`, true, "Review the current investigation"},
			{"v0_with_worker", `{"version":0,"round":0,"worker":{"machine_id":"box","session_id":"w1"},"items":null}`, true, "Review the current investigation"},
			{"v0_with_items", `{"version":0,"round":0,"items":` + itemJSON + `}`, true, "Review the current investigation"},
			{"v0_with_stale", `{"version":0,"round":0,"stale":true,"items":null}`, true, "Review the current investigation"},
			{"v0_with_round", `{"version":0,"round":1,"items":null}`, true, "Review the current investigation"},
			{"v0_with_confirmed", `{"version":0,"confirmed":1,"round":0,"items":null}`, true, "Review the current investigation"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fx, store := newLegacyFindingsFixture(t)
				id := "todo_" + tc.name
				patchID := "todo_patch_" + tc.name
				seedLegacyInvestigationTodo(t, fx, store, id, 0, tc.raw)
				seedLegacyInvestigationTodo(t, fx, store, patchID, 0, tc.raw)

				accept := fx.tool("conv1", "task_review", map[string]any{
					"todo_id": id,
					"verdict": "accepted",
					"note":    "Attempt close.",
				})
				if accept.IsError != tc.wantBlocked {
					t.Fatalf("task_review accepted IsError=%t want=%t resp=%+v", accept.IsError, tc.wantBlocked, accept)
				}
				if tc.wantSubstr != "" && !strings.Contains(accept.Content[0].Text, tc.wantSubstr) {
					t.Fatalf("task_review accepted text = %q, want substring %q", accept.Content[0].Text, tc.wantSubstr)
				}

				status, body := patchTodoDone(t, fx.s, patchID)
				if tc.wantBlocked {
					if status != http.StatusConflict {
						t.Fatalf("PATCH done=true status=%d want=409 body=%s", status, body)
					}
				} else {
					if status != http.StatusOK {
						t.Fatalf("PATCH done=true status=%d want=200 body=%s", status, body)
					}
				}
			})
		}
	})

	t.Run("task_review_cancelled_with_live_worker_and_closeout_rejections", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		reportedAt := now.Add(-time.Minute).Format(time.RFC3339)
		itemJSON := `[{"id":"f1","summary":"Real finding","next":"Fix real finding","source":"log:1"}]`

		fx, store := newLegacyFindingsFixture(t)
		legacyID := "todo_cancel_legacy_live"
		realID := "todo_cancel_real_live"
		seedLegacyInvestigationTodo(t, fx, store, legacyID, 0, withRejectionsJSON)
		seedLegacyInvestigationTodo(t, fx, store, realID, 1, `{"version":1,"confirmed":0,"round":0,"stale":false,"reported_at":"`+reportedAt+`","worker":{"machine_id":"box","session_id":"worker_real_live"},"items":`+itemJSON+`}`)
		if _, err := store.LinkTodoAgentWithSource(ctx, legacyID, "box", "worker_legacy_live", "Worker", "/code/app", "claude", "", "", "", now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, realID, "box", "worker_real_live", "Worker", "/code/app", "claude", "", "", "", now); err != nil {
			t.Fatal(err)
		}
		fx.hub.setSessions("box",
			proto.Session{SessionID: "worker_legacy_live", MachineID: "box", Status: proto.StatusWorking, Agent: "claude"},
			proto.Session{SessionID: "worker_real_live", MachineID: "box", Status: proto.StatusWorking, Agent: "claude"},
		)

		cancelLegacy := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": legacyID,
			"verdict": "cancelled",
			"note":    "Cancel legacy zero-value investigation task.",
		})
		if cancelLegacy.IsError {
			t.Fatalf("cancel legacy zero-value with live worker failed: %+v", cancelLegacy)
		}
		legacyRow, err := store.GetTodo(ctx, legacyID)
		if err != nil || legacyRow.DoneAt == nil || legacyRow.DoneBy != db.DoneByCancelled {
			t.Fatalf("expected cancelled legacy todo, got row=%+v err=%v", legacyRow, err)
		}

		cancelReal := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": realID,
			"verdict": "cancelled",
			"note":    "Attempt cancelling real non-current report with live worker.",
		})
		if !cancelReal.IsError || !strings.Contains(cancelReal.Content[0].Text, "Review the current investigation") {
			t.Fatalf("expected real non-current cancel refusal with live worker, got: %+v", cancelReal)
		}
		realRow, err := store.GetTodo(ctx, realID)
		if err != nil || realRow.DoneAt != nil {
			t.Fatalf("real non-current todo should remain open, got row=%+v err=%v", realRow, err)
		}
	})
}
