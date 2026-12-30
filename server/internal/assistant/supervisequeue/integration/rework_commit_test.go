package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func reworkService(st assistant.Store, h *autoReviewHub) *assistant.Service {
	return assistant.New(assistant.Options{Hub: h, Devices: autoReviewDevices{hub: h}, Store: func() assistant.Store { return st }, Logf: h.logf})
}

func retryRecordedRework(t *testing.T, s *assistant.Service) string {
	t.Helper()
	view := callTodoGet(t, s, arTodoID)
	_, tail, ok := strings.Cut(view, "delivery_review_key=")
	if !ok || !strings.Contains(view, "rework_delivery: not_sent") {
		t.Fatal(view)
	}
	key := strings.Fields(tail)[0]
	args := map[string]any{"todo_id": arTodoID, "verdict": "rework", "delivery_review_key": key, "note": "replacement"}
	if msg, bad := acceptAutoReview(t, s, args); bad {
		t.Fatal(msg)
	}
	if msg, bad := acceptAutoReview(t, s, args); !bad {
		t.Fatal("reused key", msg)
	}
	return key
}

type bindingTimeoutStore struct {
	*autoReviewStore
	failed string
}

func (g *bindingTimeoutStore) PutTodoSupervision(c context.Context, r db.TodoSupervisionRow) error {
	var reviews []assistant.TaskReview
	if err := json.Unmarshal(r.Reviews, &reviews); err != nil {
		return err
	}
	if len(reviews) > 0 && reviews[0].Delivery.Session != "" && g.failed == "" {
		g.failed = reviews[0].Delivery.Attempt
		return context.DeadlineExceeded
	}
	return g.autoReviewStore.PutTodoSupervision(c, r)
}

func TestReworkBindingTimeoutAllowsOneRetry(t *testing.T) {
	_, st, h := offlineReworkEnv(t)
	g := &bindingTimeoutStore{autoReviewStore: st}
	calls := 0
	h.beforeSend = func(context.Context, string, json.RawMessage) error { calls++; return nil }
	msg, bad := reviewOfflineTask(t, reworkService(g, h), "rework")
	if !bad || g.failed == "" || calls != 0 || !strings.Contains(msg, "did not receive") || !strings.Contains(msg, "deadline exceeded") || strings.Count(msg, "delivery_review_key=") != 1 {
		t.Fatal(calls, msg)
	}
	key := retryRecordedRework(t, reworkService(st, h))
	_, round := autoReviewSupervisionState(st)
	if calls != 1 || round != 1 || key == "rework:"+g.failed || !strings.Contains(msg, key) {
		t.Fatal(calls, round, msg)
	}
}

func TestUserCheckReworkRetryAtRestartTime(t *testing.T) {
	for _, later := range []bool{false, true} {
		s, st, h := offlineReworkEnv(t)
		h.sendErr = rpc.NotSent(context.Canceled)
		if msg, bad := reviewOfflineTask(t, s, "rework"); !bad {
			t.Fatal(msg)
		}
		var reviews []assistant.TaskReview
		st.mu.Lock()
		err := json.Unmarshal(st.supervision[0].Reviews, &reviews)
		if err != nil || len(reviews) != 1 {
			st.mu.Unlock()
			t.Fatal(err)
		}
		at := reviews[0].At
		if later {
			at = at.Add(time.Microsecond)
		}
		st.todos[0].ReopenedAt = &at
		st.mu.Unlock()
		h.sendErr = nil
		cold := reworkService(st, h)
		if later {
			view := callTodoGet(t, cold, arTodoID)
			_, bad := acceptAutoReview(t, cold, map[string]any{"todo_id": arTodoID, "verdict": "rework", "delivery_review_key": "rework:" + reviews[0].Delivery.Attempt})
			if !bad || strings.Contains(view, "delivery_review_key=") || len(h.snapshotSends()) != 0 {
				t.Fatal(view)
			}
			continue
		}
		retryRecordedRework(t, cold)
		if sends := h.snapshotSends(); len(sends) != 1 || !strings.Contains(sends[0].Text, "Correct the missing totals") {
			t.Fatal(sends)
		}
	}
}

func TestReworkOversizedReviewKeepsInstructions(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		s, st, h := offlineReworkEnv(t)
		if refuse {
			h.sendErr = rpc.NotSent(context.Canceled)
		}
		msg, bad := acceptAutoReview(t, s, map[string]any{"todo_id": arTodoID, "verdict": "rework", "note": "Correct the missing totals", "reason": strings.Repeat("a", 270000)})
		if bad != refuse {
			t.Fatal(msg)
		}
		if refuse {
			h.sendErr = nil
			s = reworkService(st, h)
			retryRecordedRework(t, s)
		}
		_, round := autoReviewSupervisionState(st)
		view := callTodoGet(t, s, arTodoID)
		if sends := h.snapshotSends(); round != 1 || len(sends) != 1 || !strings.Contains(sends[0].Text, "Correct the missing totals") || !strings.Contains(view, "rework_delivery: sent") {
			t.Fatal(round, sends, view)
		}
	}
}

// Hold the store response after committing, while readers still see the old task.
type reworkCommitStore struct {
	*autoReviewStore
	committed, release chan struct{}
	once               sync.Once
	fail               bool
}

func (g *reworkCommitStore) pause() { g.once.Do(func() { close(g.committed); <-g.release }) }
func (g *reworkCommitStore) EditTodo(c context.Context, id string, e db.TodoEdit, at time.Time) (*db.TodoRow, error) {
	if g.fail {
		g.pause()
		return nil, errors.New("commit rejected")
	}
	r, err := g.autoReviewStore.EditTodo(c, id, e, at)
	if err == nil && r.DoneAt != nil {
		g.pause()
	}
	return r, err
}
func (g *reworkCommitStore) ReviewTodo(c context.Context, id, reason string, a bool, at time.Time, v *db.TodoSupervisionRow, f *db.FeedRow, x db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error) {
	r, ok, err := g.autoReviewStore.ReviewTodo(c, id, reason, a, at, v, f, x, guard)
	if err == nil && ok {
		g.pause()
	}
	return r, ok, err
}
func (g *reworkCommitStore) PutTodoSupervision(c context.Context, r db.TodoSupervisionRow) error {
	err := g.autoReviewStore.PutTodoSupervision(c, r)
	if err == nil && r.Round == 2 {
		g.pause()
	}
	return err
}

func TestReworkInvalidatedBeforeCommitReturns(t *testing.T) {
	for _, action := range []string{"accepted", "cancelled", "completed", "rework", "failed"} {
		t.Run(action, func(t *testing.T) {
			_, st, h := offlineReworkEnv(t)
			g := &reworkCommitStore{autoReviewStore: st, committed: make(chan struct{}), release: make(chan struct{}), fail: action == "failed"}
			s := reworkService(g, h)
			entered := make(chan struct{})
			h.beforeSend = func(ctx context.Context, id string, raw json.RawMessage) error {
				if id != arWorkerSess {
					return nil
				}
				select {
				case <-entered:
					return nil
				default:
					close(entered)
				}
				defer close(g.release)
				select {
				case <-g.committed:
				case <-time.After(3 * time.Second):
					t.Error("commit blocked")
					return rpc.NotSent(context.Canceled)
				}
				_, round := autoReviewSupervisionState(st)
				if action == "rework" && round != 2 || autoReviewTodoDone(st) != (action != "rework" && !g.fail) {
					t.Error("wrong durable state", round)
				}
				var wire bytes.Buffer
				c, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				err := rpc.New("worker", &wire).Call(c, assistant.DeviceSessionSend, raw, nil)
				if !errors.Is(err, rpc.ErrNotSent) || wire.Len() != 0 {
					t.Errorf("obsolete RPC wrote %d bytes: %v", wire.Len(), err)
				}
				return err
			}
			done := make(chan bool, 1)
			go func() { _, bad := reviewOfflineTask(t, s, "rework"); done <- bad }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("worker not reached")
			}
			if action == "completed" || g.fail {
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest("PATCH", "/api/v1/todos/"+arTodoID, strings.NewReader(`{"done":true}`)))
				if (w.Code == 200) == g.fail {
					t.Fatal(w.Code, w.Body.String())
				}
			} else if msg, bad := reviewOfflineTask(t, s, action); bad {
				t.Fatal(msg)
			}
			if !<-done {
				t.Fatal("obsolete request succeeded")
			}
			if g.fail {
				retryRecordedRework(t, s)
			}
			want := 0
			if g.fail || action == "rework" {
				want = 1
			}
			if n := len(h.snapshotSends()); n != want {
				t.Fatal(n)
			}
		})
	}
}
