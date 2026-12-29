package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// wakeCountHub counts the follow-up messages the manager hands Agent box/s1 (a wake goes out as session.send_once).
type wakeCountHub struct {
	*resumeFakeHub
	wakes atomic.Int32
}

func (h *wakeCountHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == "session.send_once" {
		h.wakes.Add(1)
		return json.RawMessage(`{"ok":true}`), nil
	}
	return h.resumeFakeHub.DeviceCall(ctx, p)
}

const wakeTaskID = "todo_failed_start_wake"

// wakeTickStore signals when a manager's startup workTick reaches PruneSessionWork (after due wakes have run).
type wakeTickStore struct {
	*db.DB
	ticked chan struct{}
}

func (s *wakeTickStore) PruneSessionWork(ctx context.Context, before time.Time) error {
	err := s.DB.PruneSessionWork(ctx, before)
	select {
	case s.ticked <- struct{}{}:
	default:
	}
	return err
}

// wakeFixture is a task of the main conversation whose start failed once, with Agent box/s1 linked and a wake of
// that Agent's already due. ranARound: the Agent's link carries no start error, so its round ran and the failure was a
// follow-up start's; otherwise the link carries the start's failure, so no round ran.
type wakeFixture struct {
	db    *db.DB
	store *wakeTickStore
	hub   *wakeCountHub
	s     *assistant.Service
}

func newWakeFixture(t *testing.T, ranARound bool) *wakeFixture {
	t.Helper()
	database := openIsolatedManagerDB(t)
	database.UseTodoState(statestore.Machine{})
	ctx, at := t.Context(), time.Now().UTC().Add(-time.Minute)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(database.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1"}))
	must(database.CreateTodo(ctx, db.TodoRow{ID: wakeTaskID, Title: "Ship 1.3", Origin: "conv1", PlanID: "plan_wake", ItemType: db.ItemTypeTask,
		CreatedAt: at, UpdatedAt: at}))
	must(database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: wakeTaskID, Supervisor: "conv1", DoneWhen: []string{"1.3 is out"},
		Reviews: json.RawMessage(`[]`), UpdatedAt: at}))
	tasks, _ := json.Marshal([]map[string]any{{"title": "Ship 1.3", "prompt": "Ship 1.3", "machine": "box", "cwd": "/code/app",
		"permission": "bypassPermissions", "todo_id": wakeTaskID}})
	must(database.CreateTaskPlan(ctx, db.TaskPlanRow{ID: "plan_wake", Conversation: "conv1", Tasks: tasks, State: "started", CreatedAt: at, UpdatedAt: at}))
	startError := "synthetic start failure"
	if ranARound {
		startError = ""
	}
	_, err := database.LinkTodoAgentWithSource(ctx, wakeTaskID, "box", "s1", "Ship 1.3", "/code/app", "claude", startError, "plan", "", at)
	must(err)
	_, err = database.FailTodo(ctx, wakeTaskID, "synthetic start failure", at)
	must(err)
	due := time.Now().UTC().Add(-time.Second)
	must(database.PutSessionWork(ctx, db.SessionWork{MachineID: "box", SessionID: "s1", TurnAt: at, WakeAt: &due, InteractionID: "work_s1",
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, WakeAt: due}}))
	f := &wakeFixture{db: database, store: &wakeTickStore{DB: database, ticked: make(chan struct{}, 1)},
		hub: &wakeCountHub{resumeFakeHub: newResumeFakeHub()}}
	f.hub.setStartErr(errors.New("launcher_missing: claude is unavailable on box"))
	f.hub.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/u/.persona/assistant"})
	f.hub.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread,
		PaneID: "%1", Cwd: "/code/app", LastText: "I will check again in two minutes", UpdatedAt: at})
	f.s = f.manager(t)
	return f
}

// manager starts a manager on the fixture's database with the wake switch on.
func (f *wakeFixture) manager(t *testing.T) *assistant.Service {
	t.Helper()
	s := newService(assistant.Options{Hub: f.hub, Store: func() assistant.Store { return f.store }, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)
	if code, body := resumeHTTPJSON(t, s, http.MethodPut, "/api/v1/agents/triage",
		map[string]any{"enabled": true, "auto_continue": true, "wake": true, "decide": true}); code != http.StatusOK {
		t.Fatalf("turn the wakes on: %d %s", code, body)
	}
	return s
}

// failTheRetry retries the failed start, which fails again on the computer: the task fails through failTodo.
func (f *wakeFixture) failTheRetry(t *testing.T) {
	t.Helper()
	if code, body := resumeHTTPJSON(t, f.s, http.MethodPost, "/api/v1/todos/"+wakeTaskID+"/retry", map[string]any{}); code != http.StatusOK {
		t.Fatalf("retry: %d %s", code, body)
	}
	waitSettleUntil(t, "the retry's start to fail", 5*time.Second, func() bool {
		row, err := f.db.GetTodo(t.Context(), wakeTaskID)
		return err == nil && row.DoneAt != nil && row.StartError == "launcher_missing: claude is unavailable on box"
	})
}

func (f *wakeFixture) work(t *testing.T) (db.SessionWork, bool) {
	t.Helper()
	rows, err := f.db.SessionWorks(t.Context(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range rows {
		if w.MachineID == "box" && w.SessionID == "s1" {
			return w, true
		}
	}
	return db.SessionWork{}, false
}

// runTick runs manager s until its startup workTick finishes (after due wakes have been processed).
func (f *wakeFixture) runTick(t *testing.T, s *assistant.Service) {
	t.Helper()
	select {
	case <-f.store.ticked:
	default:
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	select {
	case <-f.store.ticked:
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatal("startup workTick did not complete")
	}
	cancel()
	<-done
}

// A todo whose agent failed to start retires the same follow-ups (#4489): no round ran, so the Agent's wake goes with
// the task and no tick sends it.
func TestFailedStartRetiresTheWake(t *testing.T) {
	f := newWakeFixture(t, false)
	f.failTheRetry(t)
	if w, ok := f.work(t); !ok || w.WakeAt != nil || w.Work.RetiredAt.IsZero() {
		t.Fatalf("follow-up not retired: %+v", w)
	}
	f.runTick(t, f.s)
	if n := f.hub.wakes.Load(); n != 0 {
		t.Fatalf("failTodo woke the agent: %d", n)
	}
}

// A follow-up start that fails after a round ran leaves the task open with its first round's Agent on it (#42965). The
// wake that Agent set is kept, else it would wait for nobody: it goes out once when due, and not again. #42965 names
// the work cards it keeps, not the wakes; this pins what the code does now, which its author may change.
func TestFollowUpStartFailureKeepsTheFirstRoundsWake(t *testing.T) {
	f := newWakeFixture(t, true)
	f.failTheRetry(t)
	if w, ok := f.work(t); !ok || w.WakeAt == nil || !w.Work.RetiredAt.IsZero() {
		t.Fatalf("the first round's wake did not stay: %+v", w)
	}
	f.runTick(t, f.s)
	if n := f.hub.wakes.Load(); n != 1 {
		t.Fatalf("the kept wake went out %d times, want once", n)
	}
	f.runTick(t, f.manager(t)) // another manager on the same database, as after a restart
	if n := f.hub.wakes.Load(); n != 1 {
		t.Fatalf("the kept wake went out again after a restart: %d sends", n)
	}
}

// The kept wake is the open task's: once the task is accepted or cancelled, it does not go out.
func TestFollowUpStartFailureWakeGoesWithTheClose(t *testing.T) {
	for _, verdict := range []string{"accepted", "cancelled"} {
		t.Run(verdict, func(t *testing.T) {
			f := newWakeFixture(t, true)
			f.failTheRetry(t)
			args := map[string]any{"todo_id": wakeTaskID, "verdict": verdict, "note": "settled before the wake"}
			if verdict == "accepted" {
				args["checks"] = []map[string]any{{"criterion": "1.3 is out", "met": true, "evidence": "verified: 1.3 is out"}}
			}
			if res, err := runToolJSON(t, f.s, "conv1", "task_review", args); err != nil {
				t.Fatalf("task_review %s: %v (%s)", verdict, err, res)
			}
			f.runTick(t, f.s)
			if n := f.hub.wakes.Load(); n != 0 {
				t.Fatalf("a wake of the %s task went out %d times", verdict, n)
			}
		})
	}
}
