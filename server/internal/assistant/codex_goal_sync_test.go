package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type goalSyncDevices struct {
	fakeDevices
	mu       sync.Mutex
	calls    []assistantwire.GoalSyncParams
	fail     bool
	sessions map[string]proto.Session
}

func (d *goalSyncDevices) Has(id string) bool { return id == "box" }

func (d *goalSyncDevices) Canonical(id string) string { return id }

func (d *goalSyncDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, GoalSync: true}, id == "box"
}

func (d *goalSyncDevices) Session(machine, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[session]
	return s, ok
}

func (d *goalSyncDevices) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method != assistantwire.NodeGoalSync {
		return json.RawMessage(`{}`), nil
	}
	var p assistantwire.GoalSyncParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.calls = append(d.calls, p)
	fail := d.fail
	d.mu.Unlock()
	if fail {
		return nil, context.DeadlineExceeded
	}
	reply := assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged}
	if p.Waiting {
		reply.Action = assistantwire.GoalSyncPaused
	} else {
		reply.Action = assistantwire.GoalSyncResumed
	}
	return json.Marshal(reply)
}

func (d *goalSyncDevices) snapshot() []assistantwire.GoalSyncParams {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]assistantwire.GoalSyncParams(nil), d.calls...)
}

func goalSyncTodo(waiting bool) Todo {
	t := Todo{
		ID: "todo-goal-sync", Origin: "conv1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "thread-1"}},
	}
	if waiting {
		at := time.Now().UTC()
		t.Supervision = &Supervision{State: reviewParked, Reviews: []TaskReview{{
			Verdict: reviewParked, At: at,
		}}}
	}
	return t
}

func newGoalSyncService() (*Service, *goalSyncDevices) {
	d := &goalSyncDevices{sessions: map[string]proto.Session{
		"thread-1": {SessionID: "thread-1", Agent: "codex", Goal: &proto.GoalInfo{Status: proto.GoalActive}},
	}}
	s := &Service{devs: d}
	s.logf = func(string, ...any) {}
	s.goalSyncReportFailure = func(Todo, SessionRef, string) {}
	return s, d
}

func TestCodexGoalSyncTaskParkAndWake(t *testing.T) {
	s, d := newGoalSyncService()
	ctx := context.Background()
	parked := goalSyncTodo(true)
	s.syncCodexGoalsForTask(ctx, parked)
	s.syncCodexGoalsForTask(ctx, parked) // an unrelated task write in the same park
	calls := d.snapshot()
	if len(calls) != 1 || !calls[0].Waiting || calls[0].Generation == "" {
		t.Fatalf("park calls = %+v, want one pause with a generation", calls)
	}
	wake := goalSyncTodo(false)
	s.syncCodexGoalsForTask(ctx, wake)
	s.syncCodexGoalsForTask(ctx, wake)
	calls = d.snapshot()
	if len(calls) != 2 || calls[1].Waiting || calls[1].Generation != "clear" {
		t.Fatalf("wake calls = %+v, want one resume after the pause", calls)
	}
}

func TestCodexGoalSyncFailureIsNotRetriedForSameGeneration(t *testing.T) {
	s, d := newGoalSyncService()
	d.fail = true
	task := goalSyncTodo(true)
	for i := 0; i < 3; i++ {
		s.syncCodexGoalsForTask(context.Background(), task)
	}
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("failed park sent %d calls, want 1", got)
	}
	// A new wait generation is a new state and may be attempted once.
	task.Supervision.Reviews[0].At = task.Supervision.Reviews[0].At.Add(time.Hour)
	s.syncCodexGoalsForTask(context.Background(), task)
	if got := len(d.snapshot()); got != 2 {
		t.Fatalf("new park generation sent %d total calls, want 2", got)
	}
}

func TestTaskReviewParkPausesAndAgentWakeResumesGoal(t *testing.T) {
	s, _, task := newSupervisedService(t)
	a := task.Agents[0]
	machine, session := a.MachineID, a.SessionID
	row := proto.Session{SessionID: session, Agent: "codex", Goal: &proto.GoalInfo{Status: proto.GoalActive}}
	s.devs = &goalSyncDevices{sessions: map[string]proto.Session{session: row}}
	d := s.devs.(*goalSyncDevices)
	s.goalSyncReportFailure = func(Todo, SessionRef, string) {}
	if _, err := reviewErr(s, task.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "park reaches the Codex node", func() bool { return len(d.snapshot()) == 1 })
	calls := d.snapshot()
	if !calls[0].Waiting || calls[0].SessionID.String() != session {
		t.Fatalf("task_review park sync = %+v", calls[0])
	}
	// A real Agent-start transition ends the park and must send the matching resume.
	task = todoNow(s, task.ID)
	s.taskWorking(t.Context(), machine, session, startRow{})
	waitFor(t, "wake reaches the Codex node", func() bool { return len(d.snapshot()) == 2 })
	calls = d.snapshot()
	if calls[1].Waiting || calls[1].Generation != "clear" {
		t.Fatalf("wake sync = %+v", calls[1])
	}
}

func TestTaskGoalWaitCoversStructuredWait(t *testing.T) {
	task := goalSyncTodo(false)
	task.Phase = assistantwire.TaskPhaseWaiting
	task.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate}
	waiting, generation := taskGoalWait(task)
	if !waiting || generation == "" || generation[:5] != "wait:" {
		t.Fatalf("structured wait = %v %q", waiting, generation)
	}
	task.WaitState = nil
	if waiting, _ := taskGoalWait(task); waiting {
		t.Fatal("cleared structured wait still counts as waiting")
	}
}
