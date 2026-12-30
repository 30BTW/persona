//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

// A handed-over to-do keeps its earlier link. Supervision follows the Agent that took over when the earlier session
// is offline (#6483) or is a stale hostless unknown row.

func handedOver(now time.Time) Todo {
	return Todo{ID: "t", Supervision: &Supervision{Supervisor: "main", ExpectMinutes: 40}, Agents: []TodoAgent{
		{MachineID: "box", SessionID: "old", LinkedAt: now.Add(-20 * time.Hour)},
		{MachineID: "box", SessionID: "new", LinkedAt: now.Add(-2 * time.Hour)},
	}}
}

func TestHandedOverAgentDoesNotHoldTheTaskOrStall(t *testing.T) {
	now := time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)
	todo := handedOver(now)
	old := proto.Session{MachineID: "box", SessionID: "old", Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: now.Add(-15 * time.Hour)}
	stopped := proto.Session{MachineID: "box", SessionID: "new", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: now.Add(-time.Minute)}
	failSupervisionIf(t, !taskAgentsSettled(todo, []proto.Session{old, stopped}), "the current agent stopped, but the to-do does not settle because of the agent it was handed over from")
	working := stopped
	working.Status, working.State = proto.StatusWorking, proto.StateWorking
	failSupervisionIf(t, taskAgentsSettled(todo, []proto.Session{old, working}), "settled while the current agent works")
	if got := watchSignals(todo, []proto.Session{old, stopped}, now); len(got) != 0 {
		t.Fatalf("signals from the agent it was handed over from: %+v", got)
	}
	// Unchanged for a lone offline agent: it is still the task's agent, and its silence is told.
	lone := Todo{ID: "t", Supervision: todo.Supervision, Agents: todo.Agents[:1]}
	if got := watchSignals(lone, []proto.Session{old}, now); len(got) != 1 || got[0].Kind != sigStalled {
		t.Fatalf("a lone offline agent: %+v", got)
	}
	failSupervisionIf(t, taskAgentsSettled(lone, []proto.Session{old}), "a lone offline agent settles")
	unknown := proto.Session{MachineID: "box", SessionID: "old", SourceKind: proto.SourceRuntime, Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: now.Add(-15 * time.Hour)}
	failSupervisionIf(t, taskAgentsSettled(lone, []proto.Session{unknown}), "a lone unknown runtime agent settles without transcript evidence")
}

// End to end: the agent that took the task over stops with the work unfinished; the supervisor hears it stopped short,
// although the offline agent it took over from is still linked.
func TestTakeoverStopTellsTheSupervisor(t *testing.T) {
	fastJudgeRetry(t)
	s, f, todo := newSupervisedService(t)
	f.pageTurns = true
	f.judge = `{"verdict":"not_done","reason":"还剩两项没查"}`
	ctx := context.Background()
	requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s2", "接手", "/code/app", "codex"))
	waitFor(t, "the second link", func() bool { return len(todoNow(s, todo.ID).Agents) == 2 })
	old := proto.Session{MachineID: "box", SessionID: "s1", Cwd: "/code/app", Status: proto.StatusOffline, State: proto.StateOffline,
		UpdatedAt: time.Now().Add(-15 * time.Hour)}
	turn := func(status, state, last string) {
		f.setSessions("box", old, proto.Session{MachineID: "box", SessionID: "s2", Cwd: "/code/app", Agent: "codex", Status: status,
			State: state, LastText: last, UpdatedAt: time.Now()})
	}
	f.setItems(text("assistant", "查了一半，没有全部解决。"))
	turn(proto.StatusWorking, proto.StateWorking, "")
	s.taskWorking(ctx, "box", "s2", turns.StartRow{})
	turn(proto.StatusDone, proto.StateUnread, "查了一半，没有全部解决。")
	s.taskTurnEnded(ctx, "box", "s2")
	waitFor(t, "the stopped-short message", func() bool { return len(f.notices()) == 1 })
	if n := entryLine(f.notices()[0]); !strings.Contains(n, "没做完") {
		t.Fatalf("message:\n%s", n)
	}
}

func TestStaleUnknownTakeoverStopTellsTheSupervisor(t *testing.T) {
	for _, path := range []string{"turn end event", "supervision sweep"} {
		t.Run(path, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.ownModels = true // The supervisor gets the stopped turn even without a completion judge configured.
			f.pageTurns = true
			f.settings = &Settings{Main: "conv1"}
			f.known["conv1"] = true
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			s := newStorelessService(t, f)
			shortSupervise(t, s)
			ctx := t.Context()
			todo, err := s.createTaskTodo(ctx, "Review the example change", "Check both cases.", "conv1", "", "")
			requireSupervisionOK(t, err)
			requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "conv1", []string{"Both cases checked"}, 30))
			requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s1", "", "/code/app", "codex"))
			old := proto.Session{MachineID: "box", SessionID: "s1", Cwd: "/code/app", SourceKind: proto.SourceRuntime,
				Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: todoNow(s, todo.ID).Agents[0].LinkedAt}
			requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s2", "", "/code/app", "codex"))
			working := turnRow(proto.StatusWorking, 1, "")
			working.SessionID = "s2"
			f.setSessions("box", old, working)
			s.taskWorking(ctx, "box", "s2", turns.StartRow{})
			if path == "supervision sweep" {
				sweeps(t, s, todo.ID, 1) // The ledger is kept before the transcript's turn ends.
			}
			const reply = "I checked the first case. The second is still open."
			f.setItems(turnPage("takeover", reply, true)...)
			stopped := turnRow(proto.StatusDone, 2, reply)
			stopped.SessionID = "s2"
			f.setSessions("box", old, stopped)
			if path == "supervision sweep" {
				sweeps(t, s, todo.ID, 1)
			} else {
				s.taskTurnEnded(ctx, "box", "s2")
			}
			if got := recoveryReceipts(t, s, todo.ID); len(got) != 1 || got[0].SessionID != "s2" || got[0].State != "done" {
				t.Fatalf("receipts = %+v, want one finished turn from s2", got)
			}
			waitFor(t, "the supervision notice", func() bool { return len(f.notices()) == 1 })
			if n := entryLine(f.notices()[0]); !strings.Contains(n, todo.ID) || !strings.Contains(n, "signal="+supervisequeue.SigUnjudged) {
				t.Fatalf("expected the supervisor to hear of the stopped turn, got %q", n)
			}
		})
	}
}
