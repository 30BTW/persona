//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The relay can fail independently of the task database and its outbox.
type externalRunRelayFault struct {
	*db.DB
	blocked atomic.Bool
	hit     atomic.Bool
}

func (s *externalRunRelayFault) checkBlockedRelay(key string, value any) error {
	if key == relayKey && s.blocked.Load() {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		var state relayState
		if err := json.Unmarshal(raw, &state); err != nil {
			return err
		}
		for _, g := range state.SupervisePending {
			if g.Kind == sigIdle && strings.HasPrefix(g.Key, "external-run:") {
				s.hit.Store(true)
				return errors.New("test external run relay write failure")
			}
		}
	}
	return nil
}

func (s *externalRunRelayFault) PutSetting(ctx context.Context, key string, value any) error {
	if err := s.checkBlockedRelay(key, value); err != nil {
		return err
	}
	return s.DB.PutSetting(ctx, key, value)
}

func (s *externalRunRelayFault) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error) {
	if err := s.checkBlockedRelay(key, value); err != nil {
		return 0, false, err
	}
	return s.DB.CompareSettingRevision(ctx, key, expectedRev, value)
}

func externalRunFollowUpFixture(t *testing.T, store Store) (*Service, Todo, time.Time) {
	t.Helper()
	s, _, _ := briefServiceOn(t, store, "Run the release checks")
	holdDigest(s)
	quietDigest(s) // an external run's follow-up is an idle wake, which goes at once (#22427)
	setTodosV2Enabled(t, s, true)
	todo, err := s.createTodo(t.Context(), "Release", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(t.Context(), todo.ID, "conv1", []string{"release checks complete"}, 30); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-follow-up", assistantwire.TodoExternalRunStatusRunning, at))
	if w.Code != http.StatusOK {
		t.Fatalf("running: %d %s", w.Code, w.Body.String())
	}
	return s, todo, at
}

func TestTodoExternalRunFollowUpSurvivesRelayFailure(t *testing.T) {
	for _, terminal := range []assistantwire.TodoExternalRunStatus{
		assistantwire.TodoExternalRunStatusFailed, assistantwire.TodoExternalRunStatusCancelled,
	} {
		t.Run(string(terminal), func(t *testing.T) {
			store := &externalRunRelayFault{DB: todoTestDB(t)}
			s, todo, at := externalRunFollowUpFixture(t, store)
			route := "/api/v1/todos/" + todo.ID + "/external-run"
			box, ok := s.todoOutbox()
			if !ok {
				t.Fatal("the fixture has no durable outbox")
			}
			store.blocked.Store(true)
			body := externalRunBody("workflow", "run-follow-up", terminal, at.Add(time.Second))
			w := serve(s, http.MethodPut, route, body)
			if w.Code != http.StatusOK || !store.hit.Load() {
				t.Fatalf("terminal PUT: %d %s, relay fault was hit: %t", w.Code, w.Body.String(), store.hit.Load())
			}
			stored, err := store.GetTodo(t.Context(), todo.ID)
			if err != nil || stored.ExternalRun == nil || stored.ExternalRun.Status != terminal {
				t.Fatalf("terminal binding was not committed: row=%+v err=%v", stored, err)
			}
			relayID := todo.ID + "|" + sigIdle
			if _, found := storedSupervisePending(t, s)[relayID]; found {
				t.Fatal("the blocked relay write unexpectedly succeeded")
			}
			expected, ok := externalRunFailureSignal(todoNow(s, todo.ID), *stored.ExternalRun)
			if !ok {
				t.Fatal("the failed run has no follow-up")
			}
			key := todoruntime.NewKey(todo.ID, expected.Key, todoruntime.ExternalRunFollowUp())
			requireTodoDeliveryState(t, s, key, todoruntime.Queued())

			simulateSupervisionRestart(t, s)
			store.blocked.Store(false)
			restarted, _, _ := briefServiceOn(t, store, "Recover the release")
			quietDigest(restarted) // the follow-up is an idle wake, which hands work back and goes at once (#22427)
			setTodosV2Enabled(t, restarted, true)
			w = serve(restarted, http.MethodPut, route, body)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":false`) {
				t.Fatalf("duplicate terminal PUT: %d %s", w.Code, w.Body.String())
			}
			restarted.superviseWatch(t.Context(), at.Add(2*time.Minute))
			g, found := storedSupervisePending(t, restarted)[relayID]
			if !found || g.Key != expected.Key || len(g.Deliveries) != 1 || g.Deliveries[0] != key {
				t.Fatalf("the committed follow-up did not recover: %+v", g)
			}
			pending, err := box.Pending(t.Context())
			if err != nil || len(pending) != 1 || pending[0].Key() != key {
				t.Fatalf("duplicate update changed the durable follow-up: %+v, err=%v", pending, err)
			}
			w = serve(restarted, http.MethodDelete, route, "")
			if w.Code != http.StatusOK {
				t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
			}
			if live, err := restarted.todoSignalLive(t.Context(), g); err != nil || live {
				t.Fatalf("the detached run can still be delivered: live=%t err=%v", live, err)
			}
		})
	}
}

func TestTodoExternalRunFollowUpWaitsThroughPause(t *testing.T) {
	for _, pause := range []string{"reporter stopped", "todos v2 disabled"} {
		t.Run(pause, func(t *testing.T) {
			ctx := t.Context()
			store := &externalRunRelayFault{DB: todoTestDB(t)}
			s, todo, at := externalRunFollowUpFixture(t, store)
			store.blocked.Store(true)
			route := "/api/v1/todos/" + todo.ID + "/external-run"
			body := externalRunBody("workflow", "run-follow-up", assistantwire.TodoExternalRunStatusFailed, at.Add(time.Second))
			if w := serve(s, http.MethodPut, route, body); w.Code != http.StatusOK || !store.hit.Load() {
				t.Fatalf("terminal PUT: %d %s, relay fault was hit: %t", w.Code, w.Body.String(), store.hit.Load())
			}
			current := todoNow(s, todo.ID)
			if current.ExternalRun == nil {
				t.Fatal("the terminal binding was not committed")
			}
			g, ok := externalRunFailureSignal(current, *current.ExternalRun)
			if !ok {
				t.Fatal("the failed run has no follow-up")
			}
			key := todoruntime.NewKey(todo.ID, g.Key, todoruntime.ExternalRunFollowUp())
			requireTodoDeliveryState(t, s, key, todoruntime.Queued())

			if pause == "reporter stopped" {
				s.markReporter(ctx, "server", todo.Origin)
				if w := serve(s, http.MethodPost, "/api/v1/assistant/conversations/"+todo.Origin+"/stop", ""); w.Code != http.StatusOK {
					t.Fatalf("stop: %d %s", w.Code, w.Body.String())
				}
			} else {
				setTodosV2Enabled(t, s, false)
			}
			simulateSupervisionRestart(t, s)
			store.blocked.Store(false)
			restarted, _, _ := briefServiceOn(t, store, "Resume the release")
			quietDigest(restarted)
			// The fake hub seeds fresh settings on construction; restore the flag for this pause.
			setTodosV2Enabled(t, restarted, pause == "reporter stopped")
			if pause == "reporter stopped" && !restarted.reporterStopped(ctx, todo.Origin) {
				t.Fatal("the reporting conversation did not stay stopped across restart")
			}
			if err := restarted.replayTodoOutbox(ctx); err != nil {
				t.Fatal(err)
			}
			requireTodoDeliveryState(t, restarted, key, todoruntime.Queued())
			if _, found := storedSupervisePending(t, restarted)[g.id()]; found {
				t.Fatal("the follow-up reached the relay while paused")
			}

			if pause == "reporter stopped" {
				restarted.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: todo.Origin})
			} else {
				setTodosV2Enabled(t, restarted, true)
			}
			if err := restarted.replayTodoOutbox(ctx); err != nil {
				t.Fatal(err)
			}
			if pending, found := storedSupervisePending(t, restarted)[g.id()]; !found ||
				pending.Key != g.Key || len(pending.Deliveries) != 1 || pending.Deliveries[0] != key {
				t.Fatalf("the original follow-up did not resume: %+v", pending)
			}
		})
	}
}

func TestTodoExternalRunFollowUpOutboxRollback(t *testing.T) {
	store := todoTestDB(t)
	s, todo, at := externalRunFollowUpFixture(t, store)
	route := "/api/v1/todos/" + todo.ID + "/external-run"
	body := externalRunBody("workflow", "run-follow-up", assistantwire.TodoExternalRunStatusFailed, at.Add(time.Second))
	blockOutboxWrites(t, store, `NEW.key LIKE 'assistant.todo_outbox/%'`)
	if w := serve(s, http.MethodPut, route, body); w.Code != http.StatusInternalServerError {
		t.Fatalf("failed outbox PUT: %d %s", w.Code, w.Body.String())
	}
	stored, err := store.GetTodo(t.Context(), todo.ID)
	cached := todoNow(s, todo.ID)
	if err != nil || stored.ExternalRun == nil || stored.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning ||
		cached.ExternalRun == nil || cached.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("binding escaped the aborted outbox transaction: row=%+v cached=%+v err=%v", stored, cached.ExternalRun, err)
	}
	unblockOutboxWrites(t, store)
	if w := serve(s, http.MethodPut, route, body); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":true`) {
		t.Fatalf("retry after recovery: %d %s", w.Code, w.Body.String())
	}
	var key todoruntime.Key
	if g, ok := storedSupervisePending(t, s)[todo.ID+"|"+sigIdle]; ok && len(g.Deliveries) == 1 {
		key = g.Deliveries[0]
	}
	if key.Purpose() != todoruntime.ExternalRunFollowUp() {
		t.Fatal("the retried update did not commit a follow-up")
	}
	requireTodoDeliveryState(t, s, key, todoruntime.Queued())
}
