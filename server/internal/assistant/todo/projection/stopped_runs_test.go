package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// An open to-do recorded as running with no supervisor reads as its runs once all of them have stopped (#27083): an
// Agent linked by hand after its turn ended never moves the record back, and the task workspace drew the working arc
// beside an Agent row that said Done, unread.

func stoppedRunsNow() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }

func runningRecord() *assistantwire.TodoDisplayState {
	return &assistantwire.TodoDisplayState{Section: "working", Lifecycle: "open", ExecutionState: "running"}
}

func idleRecord() *assistantwire.TodoDisplayState {
	return &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"}
}

func TestProjectionNestedWaitKeepsSourceAndDirectStep(t *testing.T) {
	list := []Facts{
		{ID: "parent", Canonical: idleRecord()},
		{ID: "child", PartOf: "parent", Title: "Prepare", Canonical: idleRecord()},
		{ID: "leaf", PartOf: "child", Title: "Get approval", Canonical: idleRecord(),
			ActiveBlockers: []assistantwire.TodoActiveBlocker{{ID: "edge", TargetRef: "Approval", State: assistantwire.TodoBlockerStateActive}}},
	}
	VisitReadRows(list, testNow, true, func(i int, v assistantwire.TodoSummary, wait *assistantwire.TodoWait, _ string, id assistantwire.TodoBlockerID) {
		if id != "edge" {
			t.Errorf("%s lost the wait's blocker: %q", list[i].ID, id)
		}
		if i < 2 && (wait == nil || wait.Step != list[i+1].Title || v.Line == nil || v.Line.Args["step"] != wait.Step) {
			t.Errorf("%s must name its direct step: line=%+v wait=%+v", list[i].ID, v.Line, wait)
		}
	}, func(i int, _ assistantwire.TodoSummary, wait *assistantwire.TodoWait, _ string, id assistantwire.TodoBlockerID) {
		if i < 2 && (wait != nil || id != "") {
			t.Errorf("parent gained a blocker of its own: %s %+v", id, wait)
		}
	})
}

func TestProjectionDeliveredStepCountsBeforeSeen(t *testing.T) {
	done := hours(-1)
	for _, state := range []*assistantwire.TodoDisplayState{nil, idleRecord()} {
		views := Views([]Facts{
			{ID: "parent", Canonical: state},
			{ID: "child", PartOf: "parent", DoneAt: &done, Canonical: &assistantwire.TodoDisplayState{Section: "done", Lifecycle: "delivered", ExecutionState: "idle"}},
		}, testNow)
		if steps := views[0].Steps; steps == nil || steps.Done != 1 || steps.Total != 1 || views[1].Section != assistantwire.TodoListSectionJustFinished {
			t.Errorf("parent %v: steps=%+v delivered section=%s", state, steps, views[1].Section)
		}
	}
}

func linkedRun(id, state string, at time.Time) (Agent, proto.Session) {
	status := proto.StatusDone
	if state == proto.StateWorking {
		status = proto.StatusWorking
	}
	return Agent{MachineID: "box", SessionID: id, Title: "Link " + id, LinkedAt: &at},
		proto.Session{MachineID: "box", SessionID: id, Title: "Run " + id, Status: status, State: state, StateSince: at, UpdatedAt: at}
}

func taskWithRuns(id string, record *assistantwire.TodoDisplayState, at time.Time, runs ...[2]string) Facts {
	f := Facts{ID: id, Title: "Task " + id, CreatedAt: at.Add(-time.Hour), UpdatedAt: at, Canonical: record}
	for _, rn := range runs {
		a, s := linkedRun(rn[0], rn[1], at)
		f.Agents = append(f.Agents, a)
		f.Sessions = append(f.Sessions, s)
	}
	return f
}

type readRow struct {
	view  assistantwire.TodoSummary
	board string
}

func readRows(list []Facts, now time.Time) []readRow {
	out := make([]readRow, len(list))
	VisitRows(list, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, board string, _ assistantwire.TodoBlockerID) {
		out[i] = readRow{view: v, board: board}
	})
	return out
}

func TestCanonicalRunningWithStoppedRunsReadsAsItsRuns(t *testing.T) {
	now := stoppedRunsNow()
	stoppedAt := now.Add(-20 * time.Hour)

	t.Run("an unread run is Just finished, as its Agent's row says", func(t *testing.T) {
		f := taskWithRuns("todo_one", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		row := readRows([]Facts{f}, now)[0]
		v := row.view
		if row.board != "pending_review" || v.Phase != assistantwire.TodoPhaseReady ||
			v.Section != assistantwire.TodoListSectionJustFinished || v.Reason != assistantwire.TodoReasonFinishedUnseen || v.Seen {
			t.Fatalf("stopped unread run = %s/%+v, want pending_review, ready/just_finished/finished_unseen", row.board, v)
		}
		if v.Line == nil || v.Line.Key != string(assistantwire.TodoLineKeyFinished) || v.Line.Args["run"] != "Run run-1" || !v.Since.Equal(stoppedAt) {
			t.Fatalf("line = %+v since %v, want finished by Run run-1 at %v", v.Line, v.Since, stoppedAt)
		}
		if c := Counts([]Facts{f}, []assistantwire.TodoSummary{v}); c.InProgress != 0 {
			t.Fatalf("counts = %+v, a stopped task is not in progress", c)
		}
	})

	t.Run("several runs: one still working keeps it in progress", func(t *testing.T) {
		f := taskWithRuns("todo_mixed", runningRecord(), stoppedAt,
			[2]string{"run-1", proto.StateUnread}, [2]string{"run-2", proto.StateWorking})
		row := readRows([]Facts{f}, now)[0]
		if row.board != "working" || row.view.Section != assistantwire.TodoListSectionWorking {
			t.Fatalf("mixed runs = %s/%+v, want working", row.board, row.view)
		}
	})

	t.Run("several runs all stopped: the unread one leads", func(t *testing.T) {
		f := taskWithRuns("todo_two", runningRecord(), stoppedAt,
			[2]string{"run-1", proto.StateIdle}, [2]string{"run-2", proto.StateUnread})
		row := readRows([]Facts{f}, now)[0]
		if row.board != "pending_review" || row.view.Line == nil || row.view.Line.Args["run"] != "Run run-2" {
			t.Fatalf("two stopped runs = %s/%+v, want pending_review led by Run run-2", row.board, row.view)
		}
	})

	t.Run("runs all seen: To do, finished and seen", func(t *testing.T) {
		f := taskWithRuns("todo_seen", runningRecord(), stoppedAt,
			[2]string{"run-1", proto.StateIdle}, [2]string{"run-2", proto.StateIdle})
		row := readRows([]Facts{f}, now)[0]
		v := row.view
		if row.board != "todo" || v.Section != assistantwire.TodoListSectionTodo || v.Reason != assistantwire.TodoReasonFinishedSeen ||
			v.Line == nil || v.Line.Key != string(assistantwire.TodoLineKeyFinishedSeen) {
			t.Fatalf("seen runs = %s/%+v, want todo/finished_seen", row.board, v)
		}
	})

	t.Run("the to-do seen since: finished_recent for a day, then To do", func(t *testing.T) {
		f := taskWithRuns("todo_looked", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		seen := now.Add(-time.Hour)
		f.SeenAt = &seen
		row := readRows([]Facts{f}, now)[0]
		if row.board != "pending_review" || row.view.Reason != assistantwire.TodoReasonFinishedRecent || !row.view.Seen ||
			!row.view.NextChangeAt.Equal(seen.Add(justFinishedFor)) {
			t.Fatalf("seen an hour ago = %s/%+v, want pending_review/finished_recent", row.board, row.view)
		}
		later := now.Add(24 * time.Hour)
		row = readRows([]Facts{f}, later)[0]
		if row.board != "todo" || row.view.Reason != assistantwire.TodoReasonFinishedSeen {
			t.Fatalf("seen a day ago = %s/%+v, want todo/finished_seen", row.board, row.view)
		}
	})

	t.Run("still running when it cannot tell or someone settles it", func(t *testing.T) {
		supervised := taskWithRuns("todo_supervised", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		supervised.Supervision = &Supervision{Supervisor: "conv_main", State: "working"}
		unlisted := taskWithRuns("todo_unlisted", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		unlisted.Sessions = nil
		starting := taskWithRuns("todo_starting", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateIdle})
		starting.Sessions[0].Starting = true
		noAgent := taskWithRuns("todo_no_agent", runningRecord(), stoppedAt)
		external := taskWithRuns("todo_external", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		external.ExternalRun = &assistantwire.TodoExternalRun{Source: "muse", RunID: "run-x", Status: assistantwire.TodoExternalRunStatusRunning, UpdatedAt: stoppedAt}
		for _, f := range []Facts{supervised, unlisted, starting, noAgent, external} {
			row := readRows([]Facts{f}, now)[0]
			if row.board != "working" {
				t.Errorf("%s = %s/%+v, want working as recorded", f.ID, row.board, row.view)
			}
		}
	})

	t.Run("a linked session waiting on the owner lifts the working record to Needs you", func(t *testing.T) {
		f := taskWithRuns("todo_asks", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateNeedsYou})
		f.Sessions[0].AttentionReason = "Trusting the directory"
		row := readRows([]Facts{f}, now)[0]
		v := row.view
		if row.board != "needs_you" || v.Phase != assistantwire.TodoPhaseNeedsYou ||
			v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonAgentAsks {
			t.Fatalf("asking run = %s/%+v, want needs_you/agent_asks", row.board, v)
		}
		if len(v.Asks) != 1 || v.Asks[0].Text != "Trusting the directory" || v.Asks[0].Run == nil ||
			v.Asks[0].Run.SessionID != "run-1" {
			t.Fatalf("asks = %+v, want the session's dialog as the owner ask", v.Asks)
		}
		if v.Line == nil || v.Line.Key != string(assistantwire.TodoLineKeyAgentAsks) || !v.Since.Equal(stoppedAt) {
			t.Fatalf("line = %+v since %v", v.Line, v.Since)
		}
	})

	t.Run("a Codex run before its first message lifts a todo record to Needs you", func(t *testing.T) {
		f := taskWithRuns("todo_first_message", idleRecord(), stoppedAt, [2]string{"run-1", proto.StateIdle})
		f.Sessions[0].AwaitingFirstMessage = true
		row := readRows([]Facts{f}, now)[0]
		if row.board != "needs_you" || row.view.Reason != assistantwire.TodoReasonAgentAsks {
			t.Fatalf("first-message wait = %s/%+v, want needs_you/agent_asks", row.board, row.view)
		}
	})

	t.Run("a card delegated to the supervisor is not the owner's wait", func(t *testing.T) {
		f := taskWithRuns("todo_delegated", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateNeedsYou})
		f.Interactions = []proto.Interaction{{
			ID: "card-1", MachineID: "box", SessionID: "run-1", Delegating: true, CreatedAt: stoppedAt,
		}}
		row := readRows([]Facts{f}, now)[0]
		if row.board != "working" {
			t.Fatalf("delegated card = %s/%+v, want working as the supervisor's own work", row.board, row.view)
		}
	})

	t.Run("every Agent moved to another to-do: nobody works on it, its steps lead it", func(t *testing.T) {
		released := stoppedAt.Add(time.Minute)
		parent := taskWithRuns("todo_moved", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		parent.Agents[0].ReleasedAt = &released
		if row := readRows([]Facts{parent}, now)[0]; row.board != "todo" || row.view.Reason != assistantwire.TodoReasonRest {
			t.Fatalf("moved away = %s/%+v, want todo/rest", row.board, row.view)
		}
		child := taskWithRuns("todo_moved_to", runningRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		child.PartOf = parent.ID
		rows := readRows([]Facts{parent, child}, now)
		if rows[0].board != "pending_review" || rows[1].board != "pending_review" {
			t.Fatalf("parent, child = %s, %s; want both pending_review", rows[0].board, rows[1].board)
		}
	})

	t.Run("an idle record keeps To do whatever its runs say", func(t *testing.T) {
		f := taskWithRuns("todo_idle", idleRecord(), stoppedAt, [2]string{"run-1", proto.StateUnread})
		if row := readRows([]Facts{f}, now)[0]; row.board != "todo" {
			t.Fatalf("idle record = %s/%+v, want todo", row.board, row.view)
		}
	})
}

func TestCanonicalParentCarriesFinishedSteps(t *testing.T) {
	now := stoppedRunsNow()
	at := now.Add(-2 * time.Hour)
	parent := func() Facts {
		return Facts{ID: "todo_parent", Title: "Parent goal", CreatedAt: at.Add(-time.Hour), UpdatedAt: at, Canonical: idleRecord()}
	}
	step := func(id string, record *assistantwire.TodoDisplayState, runs ...[2]string) Facts {
		f := taskWithRuns(id, record, at, runs...)
		f.PartOf = "todo_parent"
		return f
	}

	t.Run("steps finished and unseen, none working: the parent is Just finished", func(t *testing.T) {
		list := []Facts{parent(),
			step("todo_a", runningRecord(), [2]string{"run-a", proto.StateUnread}),
			step("todo_b", runningRecord(), [2]string{"run-b", proto.StateUnread}),
			step("todo_c", idleRecord())}
		rows := readRows(list, now)
		v := rows[0].view
		if rows[0].board != "pending_review" || v.Section != assistantwire.TodoListSectionJustFinished ||
			v.Reason != assistantwire.TodoReasonFinishedUnseen || v.Line == nil || v.Line.Args["step"] == "" {
			t.Fatalf("parent = %s/%+v, want pending_review led by a finished step", rows[0].board, v)
		}
		if v.Steps == nil || v.Steps.Total != 3 || v.Steps.Done != 0 {
			t.Fatalf("parent steps = %+v, want 0/3", v.Steps)
		}
		for i := 1; i <= 2; i++ {
			if rows[i].board != "pending_review" {
				t.Fatalf("step %s = %s, want pending_review", list[i].ID, rows[i].board)
			}
		}
	})

	t.Run("a working step still leads a parent with finished steps", func(t *testing.T) {
		list := []Facts{parent(),
			step("todo_a", runningRecord(), [2]string{"run-a", proto.StateUnread}),
			step("todo_b", runningRecord(), [2]string{"run-b", proto.StateWorking})}
		rows := readRows(list, now)
		if rows[0].board != "working" || rows[0].view.Section != assistantwire.TodoListSectionWorking ||
			rows[0].view.Line == nil || rows[0].view.Line.Args["step"] != "Task todo_b" {
			t.Fatalf("parent = %s/%+v, want working led by Task todo_b", rows[0].board, rows[0].view)
		}
	})

	t.Run("a parent whose own run finished is still led by a working step", func(t *testing.T) {
		p := taskWithRuns("todo_parent", runningRecord(), at, [2]string{"run-p", proto.StateUnread})
		list := []Facts{p, step("todo_b", runningRecord(), [2]string{"run-b", proto.StateWorking})}
		rows := readRows(list, now)
		if rows[0].board != "working" || rows[0].view.Section != assistantwire.TodoListSectionWorking {
			t.Fatalf("parent = %s/%+v, want working", rows[0].board, rows[0].view)
		}
	})

	t.Run("a delivered step or a step with nothing to look at leaves the parent in To do", func(t *testing.T) {
		done := at.Add(-time.Hour)
		delivered := step("todo_delivered", &assistantwire.TodoDisplayState{Section: "done", Lifecycle: "delivered", ExecutionState: "idle"})
		delivered.DoneAt = &done
		list := []Facts{parent(), delivered, step("todo_seen", runningRecord(), [2]string{"run-s", proto.StateIdle})}
		rows := readRows(list, now)
		if rows[0].board != "todo" || rows[0].view.Section != assistantwire.TodoListSectionTodo {
			t.Fatalf("parent = %s/%+v, want todo", rows[0].board, rows[0].view)
		}
	})
}

// The task workspace nests a whole part_of tree: a canonical parent reads its subtree, so a row never says Just
// finished above a child that still works for a grandchild of its own.
func TestCanonicalParentReadsItsWholeSubtree(t *testing.T) {
	now := stoppedRunsNow()
	at := now.Add(-2 * time.Hour)
	node := func(id, partOf string, record *assistantwire.TodoDisplayState, runs ...[2]string) Facts {
		f := taskWithRuns(id, record, at, runs...)
		f.PartOf = partOf
		return f
	}

	t.Run("a grandchild that works leads the child and the grandparent", func(t *testing.T) {
		list := []Facts{
			node("todo_root", "", idleRecord()),
			node("todo_child", "todo_root", runningRecord(), [2]string{"run-c", proto.StateUnread}),
			node("todo_grandchild", "todo_child", runningRecord(), [2]string{"run-g", proto.StateWorking}),
		}
		rows := readRows(list, now)
		for i := range list {
			if rows[i].board != "working" {
				t.Errorf("%s = %s/%+v, want working", list[i].ID, rows[i].board, rows[i].view)
			}
		}
	})

	t.Run("a grandchild finished and unseen reaches the grandparent", func(t *testing.T) {
		list := []Facts{
			node("todo_root", "", idleRecord()),
			node("todo_child", "todo_root", idleRecord()),
			node("todo_grandchild", "todo_child", runningRecord(), [2]string{"run-g", proto.StateUnread}),
		}
		rows := readRows(list, now)
		for i := range list {
			if rows[i].board != "pending_review" {
				t.Errorf("%s = %s/%+v, want pending_review", list[i].ID, rows[i].board, rows[i].view)
			}
		}
		if got := rows[0].view.Steps; got == nil || got.Total != 1 {
			t.Fatalf("root steps = %+v, want its one direct step", got)
		}
	})

	t.Run("a part_of cycle ends", func(t *testing.T) {
		list := []Facts{
			node("todo_a", "todo_b", idleRecord()),
			node("todo_b", "todo_a", runningRecord(), [2]string{"run-b", proto.StateUnread}),
		}
		rows := readRows(list, now)
		if rows[0].board != "pending_review" || rows[1].board != "pending_review" {
			t.Fatalf("cycle = %s, %s; want both pending_review", rows[0].board, rows[1].board)
		}
	})
}

// A parent with no stored state of its own, such as a project that only holds subtasks and never had an Agent, is read
// by the legacy rules; a step's finished work lifts it from To do there as a canonical parent's does (#27864), so a
// folded parent shows that something inside is ready.
func TestParentWithNoStoredStateCarriesFinishedSteps(t *testing.T) {
	now := stoppedRunsNow()
	at := now.Add(-2 * time.Hour)
	parent := func() Facts {
		return Facts{ID: "todo_parent", Title: "Parent goal", CreatedAt: at.Add(-time.Hour), UpdatedAt: at}
	}
	node := func(id, partOf string, record *assistantwire.TodoDisplayState, runs ...[2]string) Facts {
		f := taskWithRuns(id, record, at, runs...)
		f.PartOf = partOf
		return f
	}
	step := func(id string, record *assistantwire.TodoDisplayState, runs ...[2]string) Facts {
		return node(id, "todo_parent", record, runs...)
	}

	t.Run("steps finished and unseen, none working: the parent is Just finished", func(t *testing.T) {
		list := []Facts{parent(),
			step("todo_a", runningRecord(), [2]string{"run-a", proto.StateUnread}),
			step("todo_b", runningRecord(), [2]string{"run-b", proto.StateUnread}),
			step("todo_c", idleRecord())}
		rows := readRows(list, now)
		v := rows[0].view
		if rows[0].board != "pending_review" || v.Section != assistantwire.TodoListSectionJustFinished ||
			v.Reason != assistantwire.TodoReasonFinishedUnseen || v.Line == nil || v.Line.Args["step"] != "Task todo_a" {
			t.Fatalf("parent = %s/%+v, want pending_review led by Task todo_a", rows[0].board, v)
		}
		if v.Steps == nil || v.Steps.Total != 3 || v.Steps.Done != 0 || !v.Inactive.IsZero() {
			t.Fatalf("parent steps = %+v, inactive %v; want 0/3 and no Inactive mark", v.Steps, v.Inactive)
		}
		views := make([]assistantwire.TodoSummary, len(rows))
		for i := range rows {
			views[i] = rows[i].view
		}
		if c := Counts(list, views); c.Sections.JustFinished != 1 || c.Sections.Todo != 0 {
			t.Fatalf("counts = %+v, want the parent alone in Just finished", c.Sections)
		}
	})

	t.Run("a grandchild finished and unseen reaches the parent", func(t *testing.T) {
		list := []Facts{parent(),
			step("todo_child", idleRecord()),
			node("todo_grandchild", "todo_child", runningRecord(), [2]string{"run-g", proto.StateUnread})}
		rows := readRows(list, now)
		if rows[0].board != "pending_review" || rows[0].view.Section != assistantwire.TodoListSectionJustFinished {
			t.Fatalf("parent = %s/%+v, want pending_review", rows[0].board, rows[0].view)
		}
	})

	t.Run("a working step still leads", func(t *testing.T) {
		list := []Facts{parent(),
			step("todo_a", runningRecord(), [2]string{"run-a", proto.StateUnread}),
			step("todo_b", runningRecord(), [2]string{"run-b", proto.StateWorking})}
		rows := readRows(list, now)
		if rows[0].view.Section != assistantwire.TodoListSectionWorking || rows[0].view.Line == nil ||
			rows[0].view.Line.Args["step"] != "Task todo_b" {
			t.Fatalf("parent = %s/%+v, want working led by Task todo_b", rows[0].board, rows[0].view)
		}
	})

	t.Run("seen or delivered steps leave the parent in To do", func(t *testing.T) {
		done := at.Add(-time.Hour)
		delivered := step("todo_delivered", &assistantwire.TodoDisplayState{Section: "done", Lifecycle: "delivered", ExecutionState: "idle"})
		delivered.DoneAt = &done
		list := []Facts{parent(), delivered, step("todo_seen", runningRecord(), [2]string{"run-s", proto.StateIdle})}
		rows := readRows(list, now)
		if rows[0].view.Section != assistantwire.TodoListSectionTodo || rows[0].board == "pending_review" {
			t.Fatalf("parent = %s/%+v, want To do", rows[0].board, rows[0].view)
		}
	})

	t.Run("a parent put off or held by a blocker is not lifted", func(t *testing.T) {
		until := now.Add(48 * time.Hour)
		someday := parent()
		someday.SomedayUntil = &until
		blocked := parent()
		blocked.BlockerWaits = []assistantwire.TodoWait{{Kind: assistantwire.TodoWaitKindTodoHandoff, WaitingOn: "Another task", Since: at}}
		for _, tc := range []struct {
			name string
			p    Facts
			want assistantwire.TodoListSection
		}{{"someday", someday, assistantwire.TodoListSectionSomeday}, {"blocked", blocked, assistantwire.TodoListSectionWaiting}} {
			list := []Facts{tc.p, step("todo_a", runningRecord(), [2]string{"run-a", proto.StateUnread})}
			rows := readRows(list, now)
			if rows[0].view.Section != tc.want || rows[0].board == "pending_review" {
				t.Errorf("%s parent = %s/%+v, want %s", tc.name, rows[0].board, rows[0].view, tc.want)
			}
		}
	})

	t.Run("steps with no stored state roll up as before", func(t *testing.T) {
		list := []Facts{parent(), step("todo_a", nil, [2]string{"run-a", proto.StateUnread})}
		rows := readRows(list, now)
		if rows[0].board == "pending_review" || rows[0].view.Section == assistantwire.TodoListSectionJustFinished {
			t.Fatalf("legacy parent of a legacy step = %s/%+v, want the legacy rollup (no finished lift)", rows[0].board, rows[0].view)
		}
	})
}

func TestCanonicalRunningWithDismissedOrReleasedAgentsFallback(t *testing.T) {
	now := stoppedRunsNow()
	at := now.Add(-2 * time.Hour)

	t.Run("legacy open running row with all agents dismissed settles to todo", func(t *testing.T) {
		for _, sup := range []*Supervision{nil, {Supervisor: "conv_main", State: "working"}} {
			f := Facts{
				ID: "todo_dismissed", Title: "Unlinked task", CreatedAt: at.Add(-time.Hour), UpdatedAt: at,
				Canonical:          runningRecord(),
				Supervision:        sup,
				HasDismissedAgents: true,
			}
			row := readRows([]Facts{f}, now)[0]
			if row.board != "todo" || row.view.Phase != assistantwire.TodoPhaseTodo ||
				row.view.Section != assistantwire.TodoListSectionTodo || row.view.Reason != assistantwire.TodoReasonRest {
				t.Fatalf("dismissed (sup=%v) = %s/%+v, want todo/rest", sup != nil, row.board, row.view)
			}
			if c := Counts([]Facts{f}, []assistantwire.TodoSummary{row.view}); c.InProgress != 0 {
				t.Fatalf("dismissed counts = %+v, want InProgress=0", c)
			}
		}
	})

	t.Run("legacy supervised running row with every agent released settles to todo", func(t *testing.T) {
		released := at.Add(time.Minute)
		f := taskWithRuns("todo_sup_released", runningRecord(), at, [2]string{"run-1", proto.StateWorking})
		f.Supervision = &Supervision{Supervisor: "conv_main", State: "working"}
		f.Agents[0].ReleasedAt = &released
		row := readRows([]Facts{f}, now)[0]
		if row.board != "todo" || row.view.Phase != assistantwire.TodoPhaseTodo || row.view.Reason != assistantwire.TodoReasonRest {
			t.Fatalf("supervised released = %s/%+v, want todo/rest", row.board, row.view)
		}
	})

	t.Run("all agents dismissed with repo gate or blocker projects as waiting instead of working", func(t *testing.T) {
		f := Facts{
			ID: "todo_dismissed_wait", Title: "Waiting after unlink", CreatedAt: at.Add(-time.Hour), UpdatedAt: at,
			Canonical:          runningRecord(),
			HasDismissedAgents: true,
			RepoGate:           RepoGateWait("project", "https://github.com/example/project/pull/9", ""),
		}
		row := readRows([]Facts{f}, now)[0]
		if row.board != "waiting" || row.view.Phase != assistantwire.TodoPhaseWaiting || row.view.Reason != assistantwire.TodoReasonPrOpen {
			t.Fatalf("dismissed with repo gate = %s/%+v, want waiting/pr_open", row.board, row.view)
		}
	})

	t.Run("negative cases stay working or keep their canonical state", func(t *testing.T) {
		// 1. StartInFlight keeps working/starting even when prior agents were dismissed.
		starting := Facts{
			ID: "todo_starting_again", Title: "Relaunching", CreatedAt: at.Add(-time.Hour), UpdatedAt: at,
			Canonical:          runningRecord(),
			HasDismissedAgents: true,
			StartInFlight:      true,
		}
		if row := readRows([]Facts{starting}, now)[0]; row.board != "working" || row.view.Phase != assistantwire.TodoPhaseWorking || row.view.Reason != assistantwire.TodoReasonStarting {
			t.Fatalf("StartInFlight with dismissed history = %s/%+v, want working/starting", row.board, row.view)
		}

		// 2. ExternalRun bound on a legacy dismissed-running row follows the external run's own status.
		for _, tc := range []struct {
			name      string
			status    assistantwire.TodoExternalRunStatus
			wantBoard string
			wantPhase assistantwire.TodoPhase
		}{
			{"running", assistantwire.TodoExternalRunStatusRunning, "working", assistantwire.TodoPhaseWorking},
			{"waiting", assistantwire.TodoExternalRunStatusWaiting, "needs_you", assistantwire.TodoPhaseNeedsYou},
			{"done", assistantwire.TodoExternalRunStatusDone, "pending_review", assistantwire.TodoPhaseReady},
			{"failed", assistantwire.TodoExternalRunStatusFailed, "todo", assistantwire.TodoPhaseTodo},
			{"cancelled", assistantwire.TodoExternalRunStatusCancelled, "todo", assistantwire.TodoPhaseTodo},
		} {
			ext := Facts{
				ID: "todo_external_dismissed_" + tc.name, Title: "External run " + tc.name, CreatedAt: at.Add(-time.Hour), UpdatedAt: at,
				Canonical:          runningRecord(),
				HasDismissedAgents: true,
				ExternalRun:        &assistantwire.TodoExternalRun{Source: "muse", RunID: "run-1", Status: tc.status, UpdatedAt: at},
			}
			if row := readRows([]Facts{ext}, now)[0]; row.board != tc.wantBoard || row.view.Phase != tc.wantPhase {
				t.Fatalf("ExternalRun (%s) with dismissed history = %s/%+v, want %s/%s", tc.name, row.board, row.view, tc.wantBoard, tc.wantPhase)
			}
		}

		// ExternalRun (failed/cancelled) on a legacy dismissed-running row with a RepoGate lifts to waiting.
		extWait := Facts{
			ID: "todo_external_dismissed_wait", Title: "External failed with PR gate", CreatedAt: at.Add(-time.Hour), UpdatedAt: at,
			Canonical:          runningRecord(),
			HasDismissedAgents: true,
			ExternalRun:        &assistantwire.TodoExternalRun{Source: "muse", RunID: "run-1", Status: assistantwire.TodoExternalRunStatusFailed, UpdatedAt: at},
			RepoGate:           RepoGateWait("project", "https://github.com/example/project/pull/10", ""),
		}
		if row := readRows([]Facts{extWait}, now)[0]; row.board != "waiting" || row.view.Phase != assistantwire.TodoPhaseWaiting || row.view.Reason != assistantwire.TodoReasonPrOpen {
			t.Fatalf("ExternalRun failed + RepoGate with dismissed history = %s/%+v, want waiting/pr_open", row.board, row.view)
		}

		// 3. Multi-agent task where one was dismissed/released but another active agent is still running stays working.
		multi := taskWithRuns("todo_multi_active", runningRecord(), at, [2]string{"run-live", proto.StateWorking})
		multi.HasDismissedAgents = true
		multi.Supervision = &Supervision{Supervisor: "conv_main", State: "working"}
		if row := readRows([]Facts{multi}, now)[0]; row.board != "working" || row.view.Phase != assistantwire.TodoPhaseWorking || row.view.Reason != assistantwire.TodoReasonAgentRunning {
			t.Fatalf("multi-agent with live sibling = %s/%+v, want working/agent_running", row.board, row.view)
		}

		// 4. Non-running canonical states (waiting_external, needs_review, waiting_owner) are unaffected.
		for _, tc := range []struct {
			name    string
			state   *assistantwire.TodoDisplayState
			wantSec string
		}{
			{"waiting_external", &assistantwire.TodoDisplayState{Section: "waiting", Lifecycle: "open", ExecutionState: "waiting_external"}, "waiting"},
			{"needs_review", &assistantwire.TodoDisplayState{Section: "pending_review", Lifecycle: "open", ExecutionState: "needs_review"}, "pending_review"},
			{"waiting_owner", &assistantwire.TodoDisplayState{Section: "needs_you", Lifecycle: "open", ExecutionState: "waiting_owner", AskID: "ask-1"}, "needs_you"},
		} {
			f := Facts{
				ID: "todo_" + tc.name, Title: tc.name, CreatedAt: at.Add(-time.Hour), UpdatedAt: at,
				Canonical:          tc.state,
				HasDismissedAgents: true,
			}
			if row := readRows([]Facts{f}, now)[0]; row.board != tc.wantSec {
				t.Fatalf("%s with dismissed agents = %s/%+v, want %s", tc.name, row.board, row.view, tc.wantSec)
			}
		}
	})
}
