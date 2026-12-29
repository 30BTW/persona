package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type staleFailedStartHub struct {
	*readonlyFollowupHub
	mu       sync.Mutex
	resolved map[string]int
}

func (h *staleFailedStartHub) Tell(event string, params any) error {
	if event == assistantwire.EventFleetResolved {
		if fr, ok := params.(assistantwire.FleetResolved); ok {
			h.mu.Lock()
			if h.resolved == nil {
				h.resolved = map[string]int{}
			}
			h.resolved[string(fr.ID)]++
			h.mu.Unlock()
		}
	}
	return h.readonlyFollowupHub.Tell(event, params)
}

func (h *staleFailedStartHub) resolvedCount(id string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.resolved[id]
}

// TestStaleStartFailedCardClearedOnTerminalTransitionsAndSupersededRetryBlocked verifies issue #48692 end-to-end
// against real PostgreSQL state transitions:
//  1. Closing (PATCH done), cancelling (POST /cancel), or deleting (DELETE) a failed-start task emits
//     EventFleetResolved for task-failed:<id> and refuses subsequent /retry and /asks/todo:retry@.../answer calls.
//  2. A failed-start task superseded by a completed/accepted replacement task projects phase=done with
//     failed_start_superseded=true and rejects /retry (409) and /asks/todo:retry@.../answer (409 ask_stale).
func TestStaleStartFailedCardClearedOnTerminalTransitionsAndSupersededRetryBlocked(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	newEnv := func(t *testing.T) (*assistant.Service, *db.DB, *staleFailedStartHub) {
		t.Helper()
		database := openIsolatedManagerDB(t)
		database.UseTodoState(statestore.Machine{})
		hub := &staleFailedStartHub{
			readonlyFollowupHub: &readonlyFollowupHub{
				cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
				items:          map[string][]proto.Item{},
			},
			resolved: map[string]int{},
		}
		hub.setSessions("server", proto.Session{
			SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant",
		})
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{
			"machine_id": "server",
			"main":       "conv1",
		}); err != nil {
			t.Fatal(err)
		}
		svc := newService(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return database },
			Logf:  safeTestLogf(t),
		})
		t.Cleanup(svc.Close)
		return svc, database, hub
	}

	seedFailedStart := func(t *testing.T, database *db.DB, id, title string, failedAt time.Time) time.Time {
		t.Helper()
		ctx := t.Context()
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID:        id,
			Title:     title,
			Origin:    "conv1",
			PlanID:    "plan_" + id,
			ItemType:  db.ItemTypeTask,
			CreatedAt: failedAt.Add(-time.Minute),
			UpdatedAt: failedAt.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		row, err := database.FailTodo(ctx, id, "Codex paused on Hooks need review", failedAt)
		if err != nil {
			t.Fatal(err)
		}
		return *row.DoneAt
	}

	t.Run("terminal transitions resolve task-failed card and reject retry", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			method string
			path   func(id string) string
			body   string
			want   int
		}{
			{
				name:   "done",
				method: http.MethodPatch,
				path:   func(id string) string { return "/api/v1/todos/" + id },
				body:   `{"done":true,"done_reason":"accepted"}`,
				want:   http.StatusOK,
			},
			{
				name:   "cancel",
				method: http.MethodPost,
				path:   func(id string) string { return "/api/v1/todos/" + id + "/cancel" },
				body:   `{"reason":"no longer needed"}`,
				want:   http.StatusOK,
			},
			{
				name:   "delete",
				method: http.MethodDelete,
				path:   func(id string) string { return "/api/v1/todos/" + id },
				want:   http.StatusOK,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, database, hub := newEnv(t)
				id := "todo_fail_" + tc.name
				failedAt := seedFailedStart(t, database, id, "Deploy production #48692 "+tc.name, now.Add(-10*time.Minute))

				rec := httptest.NewRecorder()
				req := httptest.NewRequest(tc.method, tc.path(id), strings.NewReader(tc.body))
				svc.ServeHTTP(rec, req)
				if rec.Code != tc.want {
					t.Fatalf("%s %s: status = %d, want %d; body = %s", tc.method, tc.path(id), rec.Code, tc.want, rec.Body.String())
				}
				if got := hub.resolvedCount("task-failed:" + id); got == 0 {
					t.Fatalf("expected EventFleetResolved for task-failed:%s after %s transition", id, tc.name)
				}

				if tc.name != "delete" {
					detailRec := httptest.NewRecorder()
					svc.ServeHTTP(detailRec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+id, nil))
					if detailRec.Code != http.StatusOK {
						t.Fatalf("GET /api/v1/tasks/%s after %s = %d %s", id, tc.name, detailRec.Code, detailRec.Body.String())
					}
					var detail struct {
						Task struct {
							Phase                 string `json:"phase"`
							StartError            string `json:"start_error"`
							FailedStartSuperseded *bool  `json:"failed_start_superseded"`
						} `json:"task"`
					}
					if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
						t.Fatalf("decode task detail: %v", err)
					}
					wantPhase := "done"
					if tc.name == "cancel" {
						wantPhase = "cancelled"
					}
					if detail.Task.Phase != wantPhase || detail.Task.StartError != "" || detail.Task.FailedStartSuperseded != nil {
						t.Fatalf("task detail after %s = %+v, want phase=%s empty start_error and omitted failed_start_superseded",
							tc.name, detail.Task, wantPhase)
					}
				}

				retryRec := httptest.NewRecorder()
				svc.ServeHTTP(retryRec, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+id+"/retry", nil))
				wantRetryStatus := http.StatusConflict
				if tc.name == "delete" {
					wantRetryStatus = http.StatusNotFound
				}
				if retryRec.Code != wantRetryStatus {
					t.Fatalf("POST /api/v1/tasks/%s/retry after %s = %d, want %d; body = %s",
						id, tc.name, retryRec.Code, wantRetryStatus, retryRec.Body.String())
				}

				askSegment := url.PathEscape("todo:retry@" + failedAt.Format(time.RFC3339Nano))
				askRec := httptest.NewRecorder()
				svc.ServeHTTP(askRec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/asks/"+askSegment+"/answer", strings.NewReader(`{}`)))
				if askRec.Code != wantRetryStatus {
					t.Fatalf("POST /asks/todo:retry/answer after %s = %d, want %d; body = %s",
						tc.name, askRec.Code, wantRetryStatus, askRec.Body.String())
				}
			})
		}
	})

	t.Run("superseded failed start blocks retry and ask answer", func(t *testing.T) {
		svc, database, _ := newEnv(t)
		failedID := "todo_failed_initial"
		doneID := "todo_completed_replacement"
		failedAt := seedFailedStart(t, database, failedID, "Deploy production release #48692", now.Add(-2*time.Hour))
		doneAt := now.Add(-time.Hour)

		if err := database.CreateTodo(t.Context(), db.TodoRow{
			ID:        doneID,
			Title:     "Deploy production release #48692",
			Origin:    "conv1",
			ItemType:  db.ItemTypeTask,
			CreatedAt: failedAt.Add(10 * time.Minute),
			UpdatedAt: failedAt.Add(10 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if _, closed, err := database.ReviewTodo(t.Context(), doneID, "验收通过", true, doneAt, nil, nil, db.TodoReviewGuard{}, nil); err != nil || !closed {
			t.Fatalf("ReviewTodo(%s): closed=%v err=%v", doneID, closed, err)
		}

		// Confirm /api/v1/tasks projects the failed row as closed & superseded, not needs_you.
		listRec := httptest.NewRecorder()
		svc.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?filter=closed&include=owner_rows", nil))
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/tasks?filter=closed: %d %s", listRec.Code, listRec.Body.String())
		}
		var page struct {
			Tasks []struct {
				ID                    string `json:"id"`
				Phase                 string `json:"phase"`
				DoneReason            string `json:"done_reason"`
				FailedStartSuperseded *bool  `json:"failed_start_superseded"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode tasks page: %v", err)
		}
		var sawFailed, sawDone bool
		for _, row := range page.Tasks {
			switch row.ID {
			case failedID:
				sawFailed = true
				if row.Phase != "done" || row.FailedStartSuperseded == nil || !*row.FailedStartSuperseded {
					t.Fatalf("superseded failed row = %+v, want phase=done failed_start_superseded=true", row)
				}
			case doneID:
				sawDone = true
				if row.Phase != "done" || row.DoneReason != "验收通过" || row.FailedStartSuperseded != nil {
					t.Fatalf("completed row = %+v, want phase=done done_reason=验收通过 failed_start_superseded=nil", row)
				}
			}
		}
		if !sawFailed || !sawDone {
			t.Fatalf("closed page missing rows: sawFailed=%v sawDone=%v (%s)", sawFailed, sawDone, listRec.Body.String())
		}

		// Active list must not retain the superseded failed start in Needs You.
		activeRec := httptest.NewRecorder()
		svc.ServeHTTP(activeRec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?filter=active&include=owner_rows", nil))
		if activeRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/tasks?filter=active: %d %s", activeRec.Code, activeRec.Body.String())
		}
		if strings.Contains(activeRec.Body.String(), failedID) {
			t.Fatalf("superseded failed start %s leaked into active task list: %s", failedID, activeRec.Body.String())
		}

		// Stale client tapping Retry on the superseded failed-start card must be refused with 409.
		retryRec := httptest.NewRecorder()
		svc.ServeHTTP(retryRec, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+failedID+"/retry", nil))
		if retryRec.Code != http.StatusConflict {
			t.Fatalf("POST /api/v1/tasks/%s/retry on superseded failed start = %d, want 409; body = %s",
				failedID, retryRec.Code, retryRec.Body.String())
		}

		askSegment := url.PathEscape("todo:retry@" + failedAt.Format(time.RFC3339Nano))
		askRec := httptest.NewRecorder()
		svc.ServeHTTP(askRec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+failedID+"/asks/"+askSegment+"/answer", strings.NewReader(`{}`)))
		if askRec.Code != http.StatusConflict || !strings.Contains(askRec.Body.String(), `"ask_stale"`) {
			t.Fatalf("POST /asks/todo:retry/answer on superseded failed start = %d %s, want 409 ask_stale",
				askRec.Code, askRec.Body.String())
		}
	})
}
