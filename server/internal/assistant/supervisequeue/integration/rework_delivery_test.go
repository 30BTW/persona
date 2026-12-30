package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func offlineReworkEnv(t *testing.T) (*assistant.Service, *autoReviewStore, *autoReviewHub) {
	t.Helper()
	worker := autoReviewAcceptWorker(time.Now())
	worker.Status, worker.State = proto.StatusOffline, proto.StateOffline
	worker.Capabilities = &proto.SessionCapabilities{Read: true, Send: true}
	return newAutoReviewEnv(t, worker, nil, nil)
}

func reviewOfflineTask(t *testing.T, svc *assistant.Service, verdict string) (string, bool) {
	t.Helper()
	args := map[string]any{"todo_id": arTodoID, "verdict": verdict, "note": "Correct the missing totals"}
	if verdict == "accepted" {
		args["checks"] = autoReviewAcceptChecks()
		args["note"] = "Verified all criteria"
	}
	return acceptAutoReview(t, svc, args)
}

func TestOfflineReworkDeliveryResult(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cause   error
		unknown bool
	}{
		{"refused", errors.New("worker has exited"), false},
		{"timeout", context.DeadlineExceeded, true},
		{"disconnect", rpc.ErrDropped, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, hub := offlineReworkEnv(t)
			var attempts atomic.Int32
			hub.beforeSend = func(_ context.Context, id string, _ json.RawMessage) error {
				if id == arWorkerSess {
					attempts.Add(1)
				}
				return nil
			}
			hub.sendErr = tc.cause
			msg, failed := reviewOfflineTask(t, svc, "rework")
			if !failed || !strings.Contains(msg, tc.cause.Error()) || !strings.Contains(msg, "round 1") {
				t.Fatalf("missing delivery error: %s", msg)
			}
			if tc.unknown {
				if !strings.Contains(msg, "Delivery is unconfirmed") || !strings.Contains(msg, "Do not resend") || strings.Contains(msg, "delivery_review_key") {
					t.Fatalf("unsafe retry advice: %s", msg)
				}
			} else if !strings.Contains(msg, "did not receive") || !strings.Contains(msg, "delivery_review_key") {
				t.Fatalf("missing recovery advice: %s", msg)
			}
			st.mu.Lock()
			defer st.mu.Unlock()
			v := st.supervision[0]
			if attempts.Load() != 1 || v.State != "rework" || v.Round != 1 {
				t.Fatalf("attempts=%d state=%s round=%d", attempts.Load(), v.State, v.Round)
			}
		})
	}
}

func TestOfflineReworkAfterAcceptanceDoesNotSend(t *testing.T) {
	svc, st, hub := offlineReworkEnv(t)
	if msg, failed := reviewOfflineTask(t, svc, "accepted"); failed || !autoReviewTodoDone(st) {
		t.Fatalf("acceptance: %s", msg)
	}
	if msg, failed := reviewOfflineTask(t, svc, "rework"); !failed {
		t.Fatalf("closed task allowed rework: %s", msg)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.sends) != 0 {
		t.Fatalf("sends: %+v", hub.sends)
	}
}

func TestReworkDeliveryKeySeparatesAcceptanceAndRetry(t *testing.T) {
	for _, reviewer := range []string{arMainConv, "lead-alpha"} {
		t.Run(reviewer, func(t *testing.T) {
			_, st, h := offlineReworkEnv(t)
			if reviewer != arMainConv {
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": arMainConv, "main_machine_id": "server", "leaders": []string{reviewer}})
				st.mu.Lock()
				st.todos[0].Origin, st.supervision[0].Supervisor = reviewer, reviewer
				st.mu.Unlock()
				h.mu.Lock()
				h.sessions["server"] = append(h.sessions["server"], proto.Session{MachineID: "server", SessionID: reviewer, Assistant: true, Status: proto.StatusIdle})
				h.mu.Unlock()
			}
			svc := reworkService(st, h)
			var calls atomic.Int32
			h.beforeSend = func(context.Context, string, json.RawMessage) error {
				if calls.Add(1) == 1 {
					return rpc.NotSent(errors.New("worker unavailable"))
				}
				return nil
			}
			review := func(key, note string) (string, bool) {
				t.Helper()
				raw, err := json.Marshal(map[string]string{"todo_id": arTodoID, "verdict": "rework", "delivery_review_key": key, "note": note})
				if err != nil {
					t.Fatal(err)
				}
				res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: reviewer, Name: "task_review", Arguments: raw})
				if len(res.Content) == 0 {
					t.Fatal("no receipt")
				}
				return res.Content[0].Text, res.IsError
			}
			msg, bad := review(strings.Repeat("a", 64), "Repair the totals")
			_, tail, found := strings.Cut(msg, "delivery_review_key=")
			if !bad || !found || calls.Load() != 1 {
				t.Fatal(msg)
			}
			key := strings.TrimRight(strings.Fields(tail)[0], ".")
			if !strings.HasPrefix(key, "rework:") {
				t.Fatal(msg)
			}
			if msg, bad = review(key, ""); bad {
				t.Fatal(msg)
			}
			if msg, bad = review(key, "Do not start a new round"); !bad || !strings.Contains(msg, "no longer valid") {
				t.Fatal(msg)
			}
			sends := h.snapshotSends()
			_, round := autoReviewSupervisionState(st)
			if calls.Load() != 2 || round != 1 || len(sends) != 1 || !strings.Contains(sends[0].Text, "Repair the totals") {
				t.Fatal(calls.Load(), round, sends)
			}
		})
	}
}

func TestReworkDeliveryKeyRejectedAfterClosureOrNewRound(t *testing.T) {
	for _, action := range []string{"accepted", "rework"} {
		t.Run(action, func(t *testing.T) {
			svc, st, h := offlineReworkEnv(t)
			var calls atomic.Int32
			h.beforeSend = func(context.Context, string, json.RawMessage) error {
				if calls.Add(1) == 1 {
					return rpc.NotSent(context.Canceled)
				}
				return nil
			}
			if msg, bad := reviewOfflineTask(t, svc, "rework"); !bad {
				t.Fatal(msg)
			}
			view := callTodoGet(t, svc, arTodoID)
			_, tail, ok := strings.Cut(view, "delivery_review_key=")
			if !ok {
				t.Fatal(view)
			}
			key := strings.Fields(tail)[0]
			if msg, bad := reviewOfflineTask(t, svc, action); bad {
				t.Fatal(msg)
			}
			before := calls.Load()
			_, round := autoReviewSupervisionState(st)
			msg, bad := acceptAutoReview(t, svc, map[string]any{"todo_id": arTodoID, "verdict": "rework", "delivery_review_key": key, "note": "Must not become a new round"})
			_, after := autoReviewSupervisionState(st)
			reason := "no longer valid"
			if action == "accepted" {
				reason = "completed"
			}
			if !bad || !strings.Contains(msg, reason) || before != calls.Load() || round != after {
				t.Fatal(msg, before, calls.Load(), round, after)
			}
		})
	}
}
