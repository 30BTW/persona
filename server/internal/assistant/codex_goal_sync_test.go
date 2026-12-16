package assistant

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexgoal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type goalSyncDevices struct {
	fakeDevices
	mu            sync.Mutex
	calls         []assistantwire.GoalSyncParams
	fail          bool
	failNext      int
	attempts      int
	unchanged     bool
	terminalCode  assistantwire.GoalSyncErrorCode
	terminalError string
	liveGoal      string // the goal status the node reports having read
	sessions      map[string]proto.Session
}

func (d *goalSyncDevices) Summary(id string) (devices.Summary, bool) {
	return devices.Summary{ID: id, GoalSync: true}, id == "box"
}

func (d *goalSyncDevices) Session(machine, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[session]
	return s, ok
}

func (d *goalSyncDevices) Sessions(string) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Values(d.sessions)), true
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
	d.attempts++
	fail := d.fail || d.failNext >= d.attempts
	code, termErr := d.terminalCode, d.terminalError
	d.mu.Unlock()
	if code != "" {
		return json.Marshal(assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Code: code, Error: assistantwire.GoalSyncError(termErr)})
	}
	if fail {
		return nil, context.DeadlineExceeded
	}
	reply := assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged, Goal: d.liveGoal}
	switch {
	case p.Waiting:
		reply.Action = assistantwire.GoalSyncPaused
	case !d.unchanged:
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
	if len(calls) != 2 || calls[1].Waiting || !strings.HasPrefix(calls[1].Generation, "wake:park:") || !calls[1].WakeCheck {
		t.Fatalf("wake calls = %+v, want one checked resume after the pause", calls)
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

func TestCodexGoalWakeRetriesTransientFailureAndStopsAtThree(t *testing.T) {
	oldDelay := goalResumeRetryDelay
	goalResumeRetryDelay = time.Millisecond
	t.Cleanup(func() { goalResumeRetryDelay = oldDelay })

	s, d := newGoalSyncService()
	task := goalSyncTodo(true)
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}
	params := assistantwire.GoalSyncParams{SessionID: "thread-1", Waiting: false, Generation: "wake:park-1", WakeCheck: true}
	d.failNext = 1
	if _, err := s.resumeCodexGoalForWake(context.Background(), task, ref, params); err != nil {
		t.Fatalf("second attempt should recover: %v", err)
	}
	calls := d.snapshot()
	if len(calls) != 2 || !calls[1].Retry {
		t.Fatalf("transient recovery calls = %+v", calls)
	}

	s2, d2 := newGoalSyncService()
	d2.fail = true
	reports := 0
	s2.goalSyncReportFailure = func(Todo, SessionRef, string) { reports++ }
	if _, err := s2.resumeCodexGoalForWake(context.Background(), task, ref, params); err == nil || !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("persistent failure err = %v", err)
	}
	if _, err := s2.resumeCodexGoalForWake(context.Background(), task, ref, params); err == nil {
		t.Fatal("completed recovery failure was forgotten")
	}
	if got := len(d2.snapshot()); got != 3 || reports != 1 {
		t.Fatalf("attempts=%d reports=%d, want 3 and 1", got, reports)
	}
}

func TestTaskReviewParkPausesAndAgentWakeResumesGoal(t *testing.T) {
	s, _, task := newSupervisedService(t)
	a := task.Agents[0]
	machine, session := a.MachineID, a.SessionID
	row := proto.Session{SessionID: session, Agent: "codex", Status: proto.StatusIdle, Goal: &proto.GoalInfo{Status: proto.GoalActive}}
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
	if calls[1].Waiting || !strings.HasPrefix(calls[1].Generation, "wake:park:") || !calls[1].WakeCheck {
		t.Fatalf("wake sync = %+v", calls[1])
	}
}

func newGoalSyncServiceWithStore(t *testing.T) (*Service, *goalSyncDevices, *memStore) {
	t.Helper()
	s, d := newGoalSyncService()
	st := &memStore{}
	s.setStore(func() Store { return st })
	return s, d, st
}

// storedTerminalDoc is the durable suppression document as the store keeps it.
func storedTerminalDoc(st Store) (doc map[string]map[string]any) {
	_, _ = st.Setting(context.Background(), codexgoal.SettingsKey, &doc)
	return doc
}

func TestCodexGoalSyncTerminalFailureSuppressedAcrossRestart(t *testing.T) {
	s, d, st := newGoalSyncServiceWithStore(t)
	started := time.Now().Add(-time.Hour).UTC()
	firstRow := proto.Session{
		SessionID: "thread-1", Agent: "codex",
		Goal: &proto.GoalInfo{Status: proto.GoalActive},
	}
	firstRow.SetStartedAt(started)
	d.sessions["thread-1"] = firstRow
	var reports int
	s.goalSyncReportFailure = func(Todo, SessionRef, string) { reports++ }
	d.terminalCode = assistantwire.GoalSyncErrorTerminalFinished
	d.terminalError = "电脑上这个 Agent 的终端已经结束，这次什么都没输入"

	task := goalSyncTodo(true)
	ctx := context.Background()
	s.syncCodexGoalsForTask(ctx, task)
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("first terminal failure sent %d calls, want 1", got)
	}
	if reports != 1 {
		t.Fatalf("terminal failure reported %d times in first process, want 1", reports)
	}
	doc := storedTerminalDoc(st)
	rec, ok := doc["box\x00thread-1"]
	if !ok || rec["code"] != string(assistantwire.GoalSyncErrorTerminalFinished) || rec["alerted"] != true {
		t.Fatalf("terminal suppression doc = %+v ok=%v", doc, ok)
	}

	// A manager restart loses the in-memory generation book but keeps the settings document.
	s2, _ := newGoalSyncService()
	s2.setStore(func() Store { return st })
	s2.devs = d
	s2.syncCodexGoalsForTask(ctx, task, true) // node reconnect reconciliation
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("restart reconciliation sent %d calls for a suppressed terminal session, want still 1", got)
	}

	// Reopening the terminal gives the session a new incarnation: suppression lifts and one probe runs.
	reopened := started.Add(time.Hour)
	row := d.sessions["thread-1"]
	row.SetStartedAt(reopened)
	d.sessions["thread-1"] = row
	d.terminalCode = ""
	d.terminalError = ""
	s2.syncCodexGoalsForTask(ctx, task, true)
	if got := len(d.snapshot()); got != 2 {
		t.Fatalf("reopened session sent %d calls total, want 2", got)
	}
	if _, ok := storedTerminalDoc(st)["box\x00thread-1"]; ok {
		t.Fatal("successful probe did not clear terminal suppression")
	}
}

func TestCodexGoalSyncTransientFailureStillRetriedAfterRestart(t *testing.T) {
	s, d, st := newGoalSyncServiceWithStore(t)
	d.fail = true // manager-side timeout: no terminal code
	task := goalSyncTodo(true)
	ctx := context.Background()
	s.syncCodexGoalsForTask(ctx, task)
	if got := len(d.snapshot()); got != 1 {
		t.Fatalf("first transient failure sent %d calls, want 1", got)
	}
	if doc := storedTerminalDoc(st); len(doc) != 0 {
		t.Fatalf("transient failure persisted terminal suppression: %+v", doc)
	}
	s2, _ := newGoalSyncService()
	s2.setStore(func() Store { return st })
	s2.devs = d
	s2.syncCodexGoalsForTask(ctx, task, true)
	if got := len(d.snapshot()); got != 2 {
		t.Fatalf("restart reconciliation sent %d calls for transient failure, want 2", got)
	}
}

func TestCodexGoalWakeFenceStopsRacingPause(t *testing.T) {
	s, d := newGoalSyncService()
	ctx := context.Background()
	ref := SessionRef{MachineID: "box", SessionID: "thread-1"}
	task := goalSyncTodo(true)
	_, gen := taskGoalWait(task)
	p := assistantwire.GoalSyncParams{SessionID: "thread-1", Waiting: false, Generation: "wake:" + gen, WakeCheck: true}
	if _, err := s.resumeCodexGoalForWake(ctx, task, ref, p); err != nil {
		t.Fatal(err)
	}
	s.syncCodexGoalsForTask(ctx, task) // racing late pause swallowed
	if calls := d.snapshot(); len(calls) != 1 {
		t.Fatalf("fenced pause sent calls: %+v", calls)
	}
	s.goalSync.wakeFences.Clear(ctx, nil, s.logf, ref)
	s.syncCodexGoalsForTask(ctx, task)
	if calls := d.snapshot(); len(calls) != 2 || !calls[1].Waiting || calls[1].Generation != gen {
		t.Fatalf("want one pause %s, got %+v", gen, calls)
	}
}
func TestCodexGoalSyncPausesSharedSessionOnlyWhenEveryTaskWaits(t *testing.T) {
	// A session two open tasks share is paused only when both wait, and then once: the working one would stall (#33849).
	s, d := newGoalSyncService()
	waiting, other := goalSyncTodo(true), goalSyncTodo(false)
	other.ID = "todo-other"
	s.todos.todos = map[string]*Todo{waiting.ID: &waiting, other.ID: &other}
	for _, want := range []int{0, 1} { // a linked task is working; then every linked task waits
		s.syncCodexGoalsForTask(context.Background(), waiting)
		s.syncCodexGoalsForTask(context.Background(), other)
		pauses := slices.DeleteFunc(d.snapshot(), func(call assistantwire.GoalSyncParams) bool { return !call.Waiting })
		if len(pauses) != want {
			t.Fatalf("%d pauses of the shared session, want %d: %+v", len(pauses), want, d.snapshot())
		}
		other.Supervision = goalSyncTodo(true).Supervision
	}
}

// Each case is the cached goal status, what the node reads, and whether the pause stays. A hub wake has the node read
// the live goal even when the cached row is active and no park is remembered, without a wait's terminal check (#33849).
func TestGoalWakeBeforeSendPausedGoalNote(t *testing.T) {
	for i, tc := range [][3]string{{proto.GoalPaused, "", "kept"}, {proto.GoalPaused, "", ""}, {proto.GoalActive, proto.GoalPaused, "kept"}, {proto.GoalActive, "", ""}} {
		s, _, task := newSupervisedService(t)
		a := task.Agents[0]
		d := &goalSyncDevices{unchanged: tc[2] != "", liveGoal: tc[1], sessions: map[string]proto.Session{a.SessionID: {SessionID: a.SessionID, Agent: "codex", Goal: &proto.GoalInfo{Status: tc[0]}}}}
		s.devs = d
		p := map[string]any{"session_id": a.SessionID, "text": "wake"}
		err := s.goalWakeBeforeSend(context.Background(), a.MachineID, DeviceSessionSend, p)
		noted, calls := strings.Contains(p["text"].(string), "paused goal does not pause the task"), d.snapshot()
		if err != nil || noted != (tc[2] != "") || len(calls) != 1 || !calls[0].Live || calls[0].WakeCheck != (tc[0] == proto.GoalPaused) {
			t.Fatalf("case %d %q: err=%v note=%v calls=%+v, want the note only on a pause that stays, after one live read", i, tc, err, noted, calls)
		}
	}
}
