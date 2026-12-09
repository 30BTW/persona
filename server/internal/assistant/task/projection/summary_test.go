package projection

import (
	"reflect"
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCountUsesTheProjectedCorePhase(t *testing.T) {
	done := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	decision := assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou,
	}
	ready := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseReady}
	waiting := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWaiting}
	gate := &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent}
	// A failed start its supervisor cancelled before #5322 closed one at the review: the view reads it cancelled (#24264).
	cancelledStart := todoview.Facts{DoneAt: &done, StartError: "Worker did not start", Supervision: &todoview.Supervision{
		Supervisor: "conv", State: "cancelled", Reviews: []todoview.Review{{At: done.Add(time.Minute), Verdict: "cancelled"}}}}
	for _, tc := range []struct {
		name     string
		facts    todoview.Facts
		view     assistantwire.TodoSummary
		wait     *assistantwire.TodoWait
		wantWait assistantwire.TaskWaitKind
		phase    assistantwire.CoreTaskPhase
		counts   assistantwire.TaskListCounts
	}{
		{
			name: "deferred decision",
			view: assistantwire.TodoSummary{
				Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, Reason: assistantwire.TodoReasonCanWait,
			},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "awaits reply",
			view: assistantwire.TodoSummary{
				Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, Reason: assistantwire.TodoReasonAwaitsReply,
			},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "supervisor review", view: decision,
			facts: todoview.Facts{Supervision: &todoview.Supervision{State: "pending_review"}},
			phase: assistantwire.CoreTaskPhaseWorking, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "owner verification", view: waiting, wait: gate,
			facts: todoview.Facts{Supervision: &todoview.Supervision{State: "user_check"}},
			phase: assistantwire.CoreTaskPhasePendingReview, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
		{
			name: "finished run", view: ready,
			phase: assistantwire.CoreTaskPhaseIdle, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "dependency wait", view: waiting, wait: gate, wantWait: assistantwire.TaskWaitKindDependency,
			phase: assistantwire.CoreTaskPhaseWaiting, counts: assistantwire.TaskListCounts{Open: 1},
		},
		{
			name: "unseen delivery", view: decision,
			facts: todoview.Facts{DoneAt: &done},
			phase: assistantwire.CoreTaskPhaseDone, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "closed with an old wait and verification request", view: waiting, wait: gate,
			facts: todoview.Facts{DoneAt: &done, Supervision: &todoview.Supervision{State: "user_check"}},
			phase: assistantwire.CoreTaskPhaseDone, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "cancelled", view: waiting, wait: gate,
			facts: todoview.Facts{DoneAt: &done, CancelledAt: &done},
			phase: assistantwire.CoreTaskPhaseCancelled, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "failed start its supervisor cancelled", view: todoview.View(cancelledStart, done.Add(30*24*time.Hour)),
			facts: cancelledStart,
			phase: assistantwire.CoreTaskPhaseCancelled, counts: assistantwire.TaskListCounts{Closed: 1},
		},
		{
			name: "failed start", view: decision,
			facts: todoview.Facts{DoneAt: &done, StartError: "Worker did not start"},
			phase: assistantwire.CoreTaskPhaseNeedsYou, counts: assistantwire.TaskListCounts{Open: 1, NeedsYou: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := Summary("assistant", &tc.facts, tc.view, tc.wait, tc.wait != nil)
			var counts assistantwire.TaskListCounts
			Count(&counts, summary.Phase)
			if summary.Phase != tc.phase || counts != tc.counts {
				t.Fatalf("phase = %q, counts = %+v, want %q and %+v", summary.Phase, counts, tc.phase, tc.counts)
			}
			if tc.wantWait == "" && summary.Wait != nil || tc.wantWait != "" && (summary.Wait == nil || summary.Wait.Kind != tc.wantWait) {
				t.Fatalf("wait = %+v, want wait kind %q", summary.Wait, tc.wantWait)
			}
		})
	}
}

// An idle task says why it is idle, so stopped work does not read "not started"; since comes only from stored facts
// (#24266).
func TestIdleSaysWhy(t *testing.T) {
	at := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	todo := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Section: assistantwire.TodoListSectionTodo, Reason: assistantwire.TodoReasonRest}
	linked := []todoview.Agent{{MachineID: "box", SessionID: "s1"}}
	for _, tc := range []struct {
		name  string
		facts todoview.Facts
		view  assistantwire.TodoSummary
		want  *assistantwire.CoreTaskIdle
	}{
		{name: "nothing yet", view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonNotStarted}},
		{name: "failed start past its 48 hours", facts: todoview.Facts{DoneAt: &at, StartError: "no such directory"}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStartFailed, Since: at}},
		{name: "queued", facts: todoview.Facts{StartQueuedAt: at},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseTodo, Reason: assistantwire.TodoReasonQueued},
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonQueued, Since: at}},
		{name: "computer away, no stored time", facts: todoview.Facts{Agents: linked, OrphanReason: "offline"}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonComputerOffline}},
		{name: "Agents gone", facts: todoview.Facts{Agents: linked, OrphanReason: "closed", OrphanSince: at}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStopped, Since: at}},
		{name: "finished turn nobody closed", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseReady, Reason: assistantwire.TodoReasonFinishedUnseen, Since: at},
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonFinished, Since: at}},
		{name: "worked and stopped", facts: todoview.Facts{Agents: linked, Sessions: []proto.Session{{MachineID: "box", SessionID: "s1", UpdatedAt: at}}}, view: todo,
			want: &assistantwire.CoreTaskIdle{Reason: assistantwire.CoreTaskIdleReasonStopped, Since: at}},
		{name: "put off to Someday", facts: todoview.Facts{Agents: linked},
			view: assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseSomeday}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Summary("assistant", &tc.facts, tc.view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseIdle || !reflect.DeepEqual(got.Idle, tc.want) {
				t.Fatalf("phase %s idle %+v, want idle %+v", got.Phase, got.Idle, tc.want)
			}
		})
	}
	working := Summary("assistant", &todoview.Facts{Agents: linked}, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking}, nil, false)
	if working.Idle != nil {
		t.Fatalf("working task says why it is idle: %+v", working.Idle)
	}
}

// A to-do the assistant saved with an outside wait ("waiting for the deploy") reads on the Tasks page as Waiting with
// what it waits for, the way the page words it ("Waiting · the deploy"), not as Open.
func TestSummaryShowsTheRecordedExternalWait(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	facts := todoview.Facts{ID: "todo_release", Title: "Release check", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		WaitingKind: "external", WaitingOn: "the deploy"}
	got := Summary("assistant", &facts, todoview.View(facts, now), todoview.Wait(facts, now), false)
	want := &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal, Reason: "the deploy"}
	if got.Phase != assistantwire.CoreTaskPhaseWaiting || got.Idle != nil || !reflect.DeepEqual(got.Wait, want) {
		t.Fatalf("summary = %+v (wait %+v), want waiting on %+v", got, got.Wait, want)
	}
	facts.WaitingKind, facts.WaitingOn = "", ""
	if open := Summary("assistant", &facts, todoview.View(facts, now), todoview.Wait(facts, now), false); open.Phase != assistantwire.CoreTaskPhaseIdle || open.Wait != nil {
		t.Fatalf("with no wait recorded: %+v", open)
	}
}
