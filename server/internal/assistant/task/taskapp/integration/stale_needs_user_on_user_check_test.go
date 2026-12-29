package integration_test

import (
	"context"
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
	"github.com/nwverse/persona/server/internal/rpc"
)

type staleNeedsUserHub struct {
	*staleFailedStartHub
	sendMu  sync.Mutex
	sendErr error
}

func (h *staleNeedsUserHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == "session.send" {
		h.sendMu.Lock()
		err := h.sendErr
		h.sendMu.Unlock()
		if err != nil {
			return nil, err
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	return h.staleFailedStartHub.DeviceCall(ctx, p)
}

func (h *staleNeedsUserHub) setSendErr(err error) {
	h.sendMu.Lock()
	h.sendErr = err
	h.sendMu.Unlock()
}

// TestStaleNeedsUserDecisionClearedOnAnswerAndUserCheck verifies issue #48833 end-to-end against real PostgreSQL:
//  1. A direction-supervised task enters needs_user with selectable decision options.
//  2. Once answered and resumed with a successor agent, task_review(accepted, user_check=true) transitions Core reads
//     to phase="pending_review", ask_pending=true, supervision.state="user_check", and replaces the old needs_user ask
//     with a verification ask (empty outcome, no decision options); re-answering the old decision ask returns 409.
//  3. When answer delivery to the original agent was refused (delivery="blocked") and supervision moves on via rework
//     or accepted+user_check, Supersede retires the blocked decision ask, emits EventFleetResolved for todo-ask:<id>,
//     and never leaves the stale blocked decision in /api/v1/tasks or /api/v1/tasks/{id}.
func TestStaleNeedsUserDecisionClearedOnAnswerAndUserCheck(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	newEnv := func(t *testing.T) (*assistant.Service, *db.DB, *staleNeedsUserHub) {
		t.Helper()
		database := openIsolatedManagerDB(t)
		database.UseTodoState(statestore.Machine{})
		hub := &staleNeedsUserHub{
			staleFailedStartHub: &staleFailedStartHub{
				readonlyFollowupHub: &readonlyFollowupHub{
					cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
					items:          map[string][]proto.Item{},
				},
				resolved: map[string]int{},
			},
		}
		hub.setSessions("server",
			proto.Session{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
			proto.Session{SessionID: "conv_dir", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
			proto.Session{SessionID: "agent_orig", MachineID: "server", Status: proto.StatusIdle, Cwd: "/code/app", UpdatedAt: now.Add(-10 * time.Minute)},
			proto.Session{SessionID: "agent_succ", MachineID: "server", Status: proto.StatusIdle, Cwd: "/code/app", UpdatedAt: now},
		)
		if err := database.PutSetting(t.Context(), "assistant", map[string]any{
			"machine_id": "server",
			"main":       "conv_main",
			"leaders":    []string{"conv_dir"},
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

	seedSupervisedTask := func(t *testing.T, database *db.DB, id string) {
		t.Helper()
		ctx := t.Context()
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID:          id,
			Title:       "Sync remote host config",
			Origin:      "conv_dir",
			DirectionID: "conv_dir",
			ItemType:    db.ItemTypeTask,
			CreatedAt:   now.Add(-45 * time.Minute),
			UpdatedAt:   now.Add(-40 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.LinkTodoAgent(ctx, id, "server", "agent_orig", "Original agent", "/code/app", "claude", "", now.Add(-40*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID:           id,
			Supervisor:       "conv_dir",
			SupervisorSource: "manual",
			DoneWhen:         []string{"Verify deployment works"},
			State:            "pending_review",
			Round:            1,
			Reviews:          json.RawMessage(`[]`),
			UpdatedAt:        now.Add(-40 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	raiseNeedsUser := func(t *testing.T, svc *assistant.Service, id string) {
		t.Helper()
		args, err := json.Marshal(map[string]any{
			"todo_id":         id,
			"verdict":         "needs_user",
			"why_owner":       "only_owner_knows",
			"prior_decision":  "none",
			"new_context":     "The target host alias is not listed in the repo or config.",
			"headline":        "Which remote alias should be used?",
			"reason":          "Only the owner knows the target host alias.",
			"recommend":       "Use fallback path",
			"cost_of_waiting": "Config sync stays paused.",
			"options": []map[string]any{
				{"label": "Use fallback path", "leads_to": "Continue with fallback workspace"},
				{"label": "Provide host alias", "leads_to": "Sync against custom remote host"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "server", SessionID: "conv_dir", Name: "task_review", Arguments: args,
		})
		if res.IsError {
			t.Fatalf("task_review(needs_user) failed: %+v", res)
		}
	}

	type taskDetailWire struct {
		Task struct {
			Phase       string `json:"phase"`
			AskPending  *bool  `json:"ask_pending"`
			Supervision *struct {
				State string `json:"state"`
			} `json:"supervision"`
			Ask *struct {
				Outcome  string `json:"outcome"`
				Verdict  string `json:"verdict"`
				AskedAt  string `json:"asked_at"`
				Delivery string `json:"delivery"`
				Options  []any  `json:"options"`
			} `json:"ask"`
		} `json:"task"`
	}

	readDetail := func(t *testing.T, svc *assistant.Service, id string) taskDetailWire {
		t.Helper()
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+id, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/tasks/%s = %d %s", id, rec.Code, rec.Body.String())
		}
		var out taskDetailWire
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode task detail: %v (%s)", err, rec.Body.String())
		}
		return out
	}

	readListRow := func(t *testing.T, svc *assistant.Service, id string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?filter=active&include=owner_rows", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/tasks = %d %s", rec.Code, rec.Body.String())
		}
		var page struct {
			Tasks []map[string]any `json:"tasks"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode task list: %v", err)
		}
		for _, row := range page.Tasks {
			if row["id"] == id {
				return row
			}
		}
		t.Fatalf("task %s missing from active list: %+v", id, page.Tasks)
		return nil
	}

	t.Run("answered needs_user then user_check replaces decision ask and rejects stale replay", func(t *testing.T) {
		svc, database, hub := newEnv(t)
		id := "todo_48833_answered"
		seedSupervisedTask(t, database, id)
		raiseNeedsUser(t, svc, id)

		before := readDetail(t, svc, id)
		if before.Task.Phase != "needs_you" || before.Task.Ask == nil || before.Task.Ask.Outcome != "decide" || len(before.Task.Ask.Options) != 2 {
			t.Fatalf("initial needs_user detail = %+v, ask = %+v", before.Task, before.Task.Ask)
		}
		oldAskedAt := before.Task.Ask.AskedAt

		// Owner answers the decision card with the alternative path.
		askSegment := url.PathEscape("todo:decision@" + oldAskedAt)
		ansRec := httptest.NewRecorder()
		svc.ServeHTTP(ansRec, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+id+"/asks/"+askSegment+"/answer",
			strings.NewReader(`{"option":"Use fallback path"}`)))
		if ansRec.Code != http.StatusOK {
			t.Fatalf("answer decision = %d %s", ansRec.Code, ansRec.Body.String())
		}
		if got := hub.resolvedCount(assistantwire.TodoAskCardID(id)); got == 0 {
			t.Fatalf("expected EventFleetResolved for %s after answering decision", assistantwire.TodoAskCardID(id))
		}

		afterAnswerRow := readListRow(t, svc, id)
		if _, hasAskPending := afterAnswerRow["ask_pending"]; hasAskPending {
			t.Fatalf("list row after answer should omit ask_pending (omitempty), got %+v", afterAnswerRow)
		}
		afterAnswerDetail := readDetail(t, svc, id)
		if afterAnswerDetail.Task.Ask != nil {
			t.Fatalf("detail after answer still has ask: %+v", afterAnswerDetail.Task.Ask)
		}
		if afterAnswerDetail.Task.Supervision != nil && afterAnswerDetail.Task.Supervision.State == "needs_user" {
			t.Fatalf("supervision.state remained needs_user after answer")
		}

		// Supervisor reviews completed successor-agent work as accepted + user_check.
		reviewArgs, err := json.Marshal(map[string]any{
			"todo_id":    id,
			"verdict":    "accepted",
			"user_check": true,
			"note":       "All criteria verified; ready for owner check.",
			"reason":     "Deployment succeeded with fallback workspace.",
			"checks":     []map[string]any{{"criterion": "Verify deployment works", "met": true, "evidence": "verified"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := svc.Tool(t.Context(), assistant.ToolCall{
			MachineID: "server", SessionID: "conv_dir", Name: "task_review", Arguments: reviewArgs,
		})
		if res.IsError {
			t.Fatalf("task_review(accepted, user_check=true) failed: %+v", res)
		}

		userCheckRow := readListRow(t, svc, id)
		if userCheckRow["phase"] != "pending_review" || userCheckRow["ask_pending"] != true {
			t.Fatalf("user_check list row = %+v, want phase=pending_review ask_pending=true", userCheckRow)
		}
		if _, hasNeeds := userCheckRow["needs"]; hasNeeds {
			t.Fatalf("user_check list row should omit needs, got %+v", userCheckRow["needs"])
		}

		userCheckDetail := readDetail(t, svc, id)
		if userCheckDetail.Task.Phase != "pending_review" ||
			userCheckDetail.Task.Supervision == nil || userCheckDetail.Task.Supervision.State != "user_check" ||
			userCheckDetail.Task.Ask == nil || userCheckDetail.Task.Ask.Outcome != "" ||
			userCheckDetail.Task.Ask.Verdict == "" || len(userCheckDetail.Task.Ask.Options) != 0 ||
			userCheckDetail.Task.Ask.AskedAt == oldAskedAt {
			t.Fatalf("user_check detail = %+v, ask = %+v", userCheckDetail.Task, userCheckDetail.Task.Ask)
		}

		// Re-submitting the old answered decision ask must be refused with 409.
		staleRec := httptest.NewRecorder()
		svc.ServeHTTP(staleRec, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+id+"/asks/"+askSegment+"/answer",
			strings.NewReader(`{"option":"Use fallback path"}`)))
		if staleRec.Code != http.StatusConflict {
			t.Fatalf("replaying old needs_user ask after user_check = %d %s, want 409", staleRec.Code, staleRec.Body.String())
		}
	})

	t.Run("blocked decision is superseded by rework and by accepted user_check", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			review    map[string]any
			wantPhase string
			wantAsk   bool
		}{
			{
				name: "rework",
				review: map[string]any{
					"verdict": "rework",
					"note":    "Continue with the successor agent.",
					"checks":  []map[string]any{{"criterion": "Verify deployment works", "met": false, "evidence": "retrying"}},
				},
				wantPhase: "idle",
				wantAsk:   false,
			},
			{
				name: "user_check",
				review: map[string]any{
					"verdict":    "accepted",
					"user_check": true,
					"note":       "Successor agent completed all criteria.",
					"reason":     "Ready for owner check.",
					"checks":     []map[string]any{{"criterion": "Verify deployment works", "met": true, "evidence": "ok"}},
				},
				wantPhase: "pending_review",
				wantAsk:   true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, database, hub := newEnv(t)
				id := "todo_48833_blocked_" + tc.name
				seedSupervisedTask(t, database, id)
				raiseNeedsUser(t, svc, id)

				oldAskedAt := readDetail(t, svc, id).Task.Ask.AskedAt
				askSegment := url.PathEscape("todo:decision@" + oldAskedAt)

				// Original agent refuses delivery -> recorded answer becomes delivery="blocked".
				hub.setSendErr(&rpc.Error{Code: "dialog_open", Message: "a dialog is open"})
				blockedRec := httptest.NewRecorder()
				svc.ServeHTTP(blockedRec, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+id+"/asks/"+askSegment+"/answer",
					strings.NewReader(`{"option":"Use fallback path"}`)))
				if blockedRec.Code != http.StatusLocked {
					t.Fatalf("blocked answer = %d %s, want 423", blockedRec.Code, blockedRec.Body.String())
				}
				duringBlocked := readDetail(t, svc, id)
				if duringBlocked.Task.Ask == nil || duringBlocked.Task.Ask.Delivery != "blocked" {
					t.Fatalf("expected blocked ask before superseding review, got %+v", duringBlocked.Task.Ask)
				}

				beforeResolved := hub.resolvedCount(assistantwire.TodoAskCardID(id))
				hub.setSendErr(nil)

				reviewPayload := map[string]any{"todo_id": id}
				for k, v := range tc.review {
					reviewPayload[k] = v
				}
				rawReview, err := json.Marshal(reviewPayload)
				if err != nil {
					t.Fatal(err)
				}
				if res := svc.Tool(t.Context(), assistant.ToolCall{
					MachineID: "server", SessionID: "conv_dir", Name: "task_review", Arguments: rawReview,
				}); res.IsError {
					t.Fatalf("task_review(%s) failed: %+v", tc.name, res)
				}

				if afterResolved := hub.resolvedCount(assistantwire.TodoAskCardID(id)); afterResolved <= beforeResolved {
					t.Fatalf("expected EventFleetResolved for %s when superseding blocked ask via %s",
						assistantwire.TodoAskCardID(id), tc.name)
				}

				after := readDetail(t, svc, id)
				if tc.wantAsk {
					if after.Task.Phase != tc.wantPhase || after.Task.Ask == nil ||
						after.Task.Ask.Outcome != "" || after.Task.Ask.Delivery == "blocked" || len(after.Task.Ask.Options) != 0 {
						t.Fatalf("detail after %s = %+v, ask = %+v; want clean user_check ask", tc.name, after.Task, after.Task.Ask)
					}
				} else {
					if after.Task.Ask != nil {
						t.Fatalf("detail after %s still exposes stale blocked ask: %+v", tc.name, after.Task.Ask)
					}
				}
			})
		}
	})
}
