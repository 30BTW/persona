package schedule

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// launcherHost scripts the device/session lookups readyFor needs.
type launcherHost struct {
	Host
	sessions map[[2]string]proto.Session
}

func (h *launcherHost) Device(context.Context, string) (assistantwire.Device, bool) {
	return assistantwire.Device{}, true
}
func (h *launcherHost) Session(_ context.Context, machine, id string) (proto.Session, bool) {
	s, ok := h.sessions[[2]string{machine, id}]
	return s, ok
}

func TestReadyForJudgesTheRunLauncher(t *testing.T) {
	// A task continuing a session on the main machine resolves its launcher from that session. The failed model
	// step belongs to the "gw" launcher: a "claude" session does not wait on it, a "gw" session does.
	r := readiness.Readiness{
		Mode:     readiness.ReadinessSetup,
		Launcher: "claude",
		Machine:  &readiness.ReadinessMachine{ID: "server"},
		Steps: []readiness.ReadinessStep{{
			ID: readiness.StepModel, State: readiness.StepProblem, Launcher: "gw", Code: proto.TurnErrorModelRoute,
		}},
	}
	h := &launcherHost{sessions: map[[2]string]proto.Session{
		{"server", "main"}:  {MachineID: "server", SessionID: "main", Launcher: "claude"},
		{"server", "gwjob"}: {MachineID: "server", SessionID: "gwjob", Launcher: "gw"},
	}}
	c := New(h, WithTestPorts())
	claudeTask := Task{ID: "morning", Repeat: RepeatDaily, SessionID: "main", MachineID: "server"}
	gwTask := Task{ID: "gwjob", Repeat: RepeatDaily, SessionID: "gwjob", MachineID: "server"}

	if ok, st := c.readyFor(context.Background(), claudeTask, r); !ok {
		t.Fatalf("a routine on Main chat's launcher does not wait on the pick's failure: %+v", st)
	}
	if ok, st := c.readyFor(context.Background(), gwTask, r); ok || st.ID != readiness.StepModel {
		t.Fatalf("a routine on the pick's launcher waits on the failure: ok=%v step=%+v", ok, st)
	}
}

type evidenceHost struct {
	Host
	testPorts
	todo     ScheduledTodo
	origins  map[string]TaskOrigin
	items    map[[2]string][]proto.Item
	reads    map[[2]string]bool
	override time.Duration
	// originsFailed makes TaskOrigins report a cold-read failure: the fail-closed branch marks every agent unreadable.
	originsFailed bool
}

func (h *evidenceHost) ScheduledAskAfterOverride() time.Duration { return h.override }

func (h *evidenceHost) ScheduledTodo(string) (ScheduledTodo, bool) { return h.todo, true }
func (h *evidenceHost) TaskOrigins(context.Context) (map[string]TaskOrigin, bool) {
	return h.origins, !h.originsFailed
}
func (h *evidenceHost) LastTurnItems(_ context.Context, machine, sid string) ([]proto.Item, bool) {
	k := [2]string{machine, sid}
	if ok, known := h.reads[k]; known && !ok {
		return nil, false
	}
	return h.items[k], true
}

type evidenceTodo struct {
	agents  []ScheduledTodoAgent
	waiting string
	sv      ScheduledTodoSupervision
}

func (e evidenceTodo) ID() string                      { return "todo-1" }
func (e evidenceTodo) Origin() string                  { return "conv1" }
func (e evidenceTodo) Title() string                   { return "t" }
func (e evidenceTodo) WaitingKind() string             { return e.waiting }
func (e evidenceTodo) DoneAt() *time.Time              { return nil }
func (e evidenceTodo) CancelledAt() *time.Time         { return nil }
func (e evidenceTodo) Agents() []ScheduledTodoAgent    { return e.agents }
func (e evidenceTodo) Lineage() []ScheduledTodoLineage { return nil }
func (e evidenceTodo) Supervision() ScheduledTodoSupervision {
	return e.sv
}

type evidenceAgent struct {
	machine, sid string
	released     *time.Time
}

func (a evidenceAgent) MachineID() string      { return a.machine }
func (a evidenceAgent) SessionID() string      { return a.sid }
func (a evidenceAgent) ReleasedAt() *time.Time { return a.released }
func (a evidenceAgent) DismissedAt() *time.Time {
	return nil
}

type evidenceSupervision struct {
	criteria []ScheduledCriterion
	progress ScheduledProgressReport
}

func (s evidenceSupervision) Supervisor() string { return "conv1" }
func (s evidenceSupervision) State() string      { return "" }
func (s evidenceSupervision) ExpectMinutes() int { return 90 }
func (s evidenceSupervision) Criteria() []ScheduledCriterion {
	return s.criteria
}
func (s evidenceSupervision) Progress() ScheduledProgressReport { return s.progress }
func (s evidenceSupervision) Reviews() []ScheduledReview        { return nil }
func (s evidenceSupervision) Parking() ScheduledParking         { return nil }

type evidenceCriterion struct{ criterion, state string }

func (c evidenceCriterion) Criterion() string { return c.criterion }
func (c evidenceCriterion) State() string     { return c.state }

type evidenceProgress struct {
	kind, text, detail string
	step, steps        int
}

func (p evidenceProgress) Kind() string   { return p.kind }
func (p evidenceProgress) Text() string   { return p.text }
func (p evidenceProgress) Detail() string { return p.detail }
func (p evidenceProgress) Step() int      { return p.step }
func (p evidenceProgress) Steps() int     { return p.steps }

func TestScheduledTodoSnapshotMapsEvidence(t *testing.T) {
	// The working Agent's answer and tool calls are hashed; the replacement Agent owned by this task through its
	// origin is excluded even though it has no released marker.
	h := &evidenceHost{
		origins: map[string]TaskOrigin{
			"worker":      testOrigin{"box", false, ""},
			"replacement": testOrigin{"other-box", true, "todo-1"},
		},
		items: map[[2]string][]proto.Item{
			{"box", "worker"}: {
				{Kind: proto.KindText, Role: "assistant", Text: "Produced a new artifact."},
			},
		},
	}
	todo := evidenceTodo{
		agents: []ScheduledTodoAgent{
			evidenceAgent{machine: "box", sid: "worker"},
			evidenceAgent{machine: "other-box", sid: "replacement"},
		},
		sv: evidenceSupervision{
			criteria: []ScheduledCriterion{evidenceCriterion{criterion: "done", state: "met"}},
			progress: evidenceProgress{kind: "progress", text: "report", detail: "d", step: 1, steps: 2},
		},
	}
	h.todo = todo
	c := New(h, WithTestPorts(), WithTodoBook(h))
	task := Task{ID: "todo-1", MachineID: "server", SessionID: "check", RunMachineID: "server", RunSessionID: "check"}
	snap, ok := c.scheduledTodoSnapshot(context.Background(), task, ScheduleRun{
		MachineID: "server", SessionID: "check",
	})
	if !ok {
		t.Fatal("an open to-do yields an active snapshot")
	}
	if snap.Unknown || snap.GlobalUnknown {
		t.Fatalf("all agents read: %+v", snap)
	}
	if len(snap.Answers) != 1 {
		t.Fatalf("only the non-owned agent's answer is hashed: %+v", snap.Answers)
	}
	if len(snap.Seen) != 0 {
		t.Fatalf("no tool calls means no Seen entries: %+v", snap.Seen)
	}
	if got := snap.Criteria["done"]; got != "met" {
		t.Fatalf("criteria mapped: %q", got)
	}
	if snap.Report != EvidenceHash([]any{"report", "d", 1, 2}) {
		t.Fatalf("progress report hash: %q", snap.Report)
	}
}

func TestScheduledTodoSnapshotMarksUnreadableAgents(t *testing.T) {
	h := &evidenceHost{
		origins: map[string]TaskOrigin{"worker": testOrigin{"box", false, ""}},
		reads:   map[[2]string]bool{{"box", "worker"}: false},
		items:   map[[2]string][]proto.Item{},
	}
	h.todo = evidenceTodo{agents: []ScheduledTodoAgent{evidenceAgent{machine: "box", sid: "worker"}}, sv: evidenceSupervision{}}
	c := New(h, WithTestPorts(), WithTodoBook(h))
	snap, _ := c.scheduledTodoSnapshot(context.Background(), Task{ID: "todo-1"}, ScheduleRun{})
	key := EvidenceHash([2]string{"box", "worker"})
	if !snap.Unknown || !snap.Unreadable[key] {
		t.Fatalf("an unreadable agent is unknown and listed: %+v", snap)
	}
}

// An origins cold-read failure is the fail-closed boundary: GlobalUnknown is set and every agent is listed as
// unreadable even when its turn items are available, because ownership could not be proven.
func TestScheduledTodoSnapshotOriginsReadFailureMarksEveryAgent(t *testing.T) {
	h := &evidenceHost{
		originsFailed: true,
		items: map[[2]string][]proto.Item{
			{"box", "worker"}: {{Kind: proto.KindText, Role: "assistant", Text: "answer"}},
		},
	}
	h.todo = evidenceTodo{agents: []ScheduledTodoAgent{
		evidenceAgent{machine: "box", sid: "worker"},
		evidenceAgent{machine: "other-box", sid: "replacement"},
	}, sv: evidenceSupervision{}}
	c := New(h, WithTestPorts(), WithTodoBook(h))
	snap, active := c.scheduledTodoSnapshot(context.Background(), Task{ID: "todo-1"}, ScheduleRun{})
	if !active {
		t.Fatal("the snapshot is still active when origins could not be read")
	}
	if !snap.Unknown || !snap.GlobalUnknown {
		t.Fatalf("an origins failure must be globally unknown: %+v", snap)
	}
	if len(snap.Unreadable) != 2 {
		t.Fatalf("every agent must be unreadable: %+v", snap.Unreadable)
	}
	for _, a := range h.todo.Agents() {
		if !snap.Unreadable[EvidenceHash([2]string{a.MachineID(), a.SessionID()})] {
			t.Fatalf("agent %s/%s missing from unreadable set", a.MachineID(), a.SessionID())
		}
	}
	if len(snap.Answers) != 0 {
		t.Fatalf("no answer is trusted without origins: %+v", snap.Answers)
	}
}

func TestScheduledTodoSnapshotHashesNULAnswer(t *testing.T) {
	// The stored key is a hash of the pair; a NUL in the answer text never reaches a NUL-delimited key.
	h := &evidenceHost{
		origins: map[string]TaskOrigin{"worker": testOrigin{"box", false, ""}},
		items: map[[2]string][]proto.Item{
			{"box", "worker"}: {{Kind: proto.KindText, Role: "assistant", Text: "a\x00b"}},
		}}
	h.todo = evidenceTodo{agents: []ScheduledTodoAgent{evidenceAgent{machine: "box", sid: "worker"}}, sv: evidenceSupervision{}}
	c := New(h, WithTestPorts(), WithTodoBook(h))
	snap, _ := c.scheduledTodoSnapshot(context.Background(), Task{ID: "todo-1"}, ScheduleRun{})
	for key := range snap.Answers {
		if key == "" || stringsContainsNUL(key) {
			t.Fatalf("answer key must be a NUL-free hash: %q", key)
		}
	}
}

type testOrigin struct {
	machine string
	task    bool
	ref     string
}

func (o testOrigin) Machine() string { return o.machine }
func (o testOrigin) IsTask() bool    { return o.task }
func (o testOrigin) Ref() string     { return o.ref }

func stringsContainsNUL(s string) bool {
	for _, r := range s {
		if r == 0 {
			return true
		}
	}
	return false
}

func TestAskAfterUsesExpectMinutesFloorAndOverride(t *testing.T) {
	h := &evidenceHost{}
	h.todo = evidenceTodo{sv: evidenceSupervision{}}
	c := New(h, WithTestPorts(), WithTodoBook(h))
	if got := c.askAfter(h.todo); got != supervisepure.SpinAfter(90) || got != 135*time.Minute {
		t.Fatalf("expect-minutes floor = %v, want %v", got, 135*time.Minute)
	}
	h.todo = evidenceTodo{sv: evidenceSupervision{}}
	h.override = 7 * time.Minute
	if got := c.askAfter(h.todo); got != 7*time.Minute {
		t.Fatalf("configured override = %v, want 7m", got)
	}
}
