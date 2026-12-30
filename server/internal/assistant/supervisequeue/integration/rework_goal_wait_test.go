package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/codexgoal/codexgoaltest"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type reworkGoalDevices struct {
	autoReviewDevices
	goal codexgoaltest.Node
}

func (d *reworkGoalDevices) Summary(machine string) (devices.Summary, bool) {
	summary, ok := d.autoReviewDevices.Summary(machine)
	summary.GoalSync = machine == "box"
	return summary, ok
}

func (d *reworkGoalDevices) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.goal.Answer(method, raw)
}

func TestCodexReworkSupersedesPreviousWait(t *testing.T) {
	t.Run("review dispatch", func(t *testing.T) { testCodexReworkWait(t, false) })
	t.Run("supervisor resend", func(t *testing.T) { testCodexReworkWait(t, true) })
}

func testCodexReworkWait(t *testing.T, resend bool) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		firstWait := now.Add(-time.Minute)
		worker := proto.Session{MachineID: "box", SessionID: arWorkerSess, Launcher: "codex", Agent: "codex",
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now, Goal: &proto.GoalInfo{Status: proto.GoalActive}}
		worker.SetGoalTurn(true) // The last turn before the explicit wake was a goal continuation.
		hub := &autoReviewHub{
			hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: wire.Placement{MachineID: "server"}},
			sessions: map[string][]proto.Session{
				"server": {{MachineID: "server", SessionID: arMainConv, Assistant: true, Status: proto.StatusIdle}},
				"box":    {worker},
			},
		}
		d := &reworkGoalDevices{autoReviewDevices: autoReviewDevices{hub: hub}, goal: codexgoaltest.Node{Goal: wire.GoalSyncStatusActive}}
		base := newBacklogStore(false)
		base.seedSetting("assistant", map[string]string{"machine_id": "server", "main": arMainConv, "main_machine_id": "server"})
		base.todos = []db.TodoRow{{ID: arTodoID, Title: "Verify a change", Origin: arMainConv, ItemType: db.ItemTypeTask, CreatedAt: now.Add(-time.Hour)}}
		base.supervision = []db.TodoSupervisionRow{{TodoID: arTodoID, Supervisor: arMainConv, DoneWhen: []string{"Unit tests pass"}, UpdatedAt: firstWait}}
		base.seedSetting(db.TodoStagesKey, map[string]stages.TodoStage{arTodoID: {
			Phase: wire.TaskPhaseWaiting, RuntimeAt: firstWait,
			WaitState: &wire.TaskWaitState{WaitingOn: wire.WaitExternal, Target: wire.TaskWaitTarget{Ref: "https://example.invalid/review"}, Reason: "Waiting for review"},
			Check:     &wire.TaskCheck{Verdict: "waiting", At: firstWait, WorkSince: firstWait.Add(-time.Minute)},
		}})
		st := &autoReviewStore{backlogStore: base, agents: []db.TodoAgentRow{
			{TodoID: arTodoID, MachineID: "box", SessionID: worker.SessionID, Agent: "codex", LinkedAt: now.Add(-time.Hour)},
		}}
		svc := assistant.New(assistant.Options{Hub: hub, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: hub.logf})

		readStage := func() stages.TodoStage {
			t.Helper()
			var all map[string]stages.TodoStage
			if ok, err := st.Setting(ctx, db.TodoStagesKey, &all); !ok || err != nil {
				t.Fatalf("read task stages: found=%v, err=%v", ok, err)
			}
			return all[arTodoID]
		}
		list := func() {
			hub.mu.Lock()
			hub.sessions["box"] = []proto.Session{worker}
			hub.mu.Unlock()
			svc.NodeEvent("box", "sessions.changed", nil)
			synctest.Wait()
		}
		list()
		_ = callTodoGet(t, svc, arTodoID)
		svc.NodeConnected(ctx, "box")
		synctest.Wait()
		if d.goal.Goal != wire.GoalSyncStatusPaused || len(d.goal.Pauses()) != 1 {
			t.Fatalf("the first wait did not pause the goal: %+v", d.goal.Calls())
		}
		if resend {
			hub.mu.Lock()
			hub.sendErr = errors.New("send refused")
			hub.mu.Unlock()
		}
		text, failed := acceptAutoReview(t, svc, map[string]any{
			"todo_id": arTodoID, "verdict": "rework", "note": "Re-run verification after applying the review.",
		})
		if failed != resend {
			t.Fatalf("rework send returned failed=%v: %s", failed, text)
		}
		if resend {
			if stage := readStage(); stage.Phase != wire.TaskPhaseWaiting {
				t.Fatalf("a refused message changed the phase to %s", stage.Phase)
			}
			hub.mu.Lock()
			hub.sendErr = nil
			hub.mu.Unlock()
			args := json.RawMessage(`{"machine":"box","session_id":"worker-s1","text":"Re-run verification after applying the review."}`)
			if result := svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: arMainConv, Name: "agent_send", Arguments: args}); result.IsError {
				t.Fatal(toolResultText(result))
			}
		}
		synctest.Wait()
		sends := hub.snapshotSends()
		if d.goal.Goal != wire.GoalSyncStatusActive || len(sends) != 1 || !strings.Contains(sends[0].Text, "Re-run verification") {
			t.Fatalf("the worker did not receive its rework with an active goal: sends=%+v sync=%+v", sends, d.goal.Calls())
		}
		worker.Status, worker.State, worker.Rev, worker.UpdatedAt = proto.StatusWorking, proto.StateWorking, 2, time.Now()
		worker.SetGoalTurn(false)
		list()
		<-time.After(11 * time.Minute) // Advance the synthetic clock past the wake fence.
		list()
		svc.NodeConnected(ctx, "box")
		synctest.Wait()
		stage := readStage()
		if stage.Phase != wire.TaskPhaseWorking || stage.WaitState != nil || stage.Check != nil ||
			len(d.goal.Pauses()) != 1 || d.goal.Goal != wire.GoalSyncStatusActive {
			t.Fatalf("active rework retained the first round's wait or paused again: phase=%s wait=%+v check=%+v sync=%+v, logs: %s",
				stage.Phase, stage.WaitState, stage.Check, d.goal.Calls(), hub.dumpLogs())
		}

		wait := json.RawMessage(`{"name":"report_to_supervisor","session_id":"worker-s1","args":{"kind":"progress","text":"Verification is ready for review","phase":"waiting","wait_state":{"waiting_on":"external","wait_target":{"ref":"https://example.invalid/review-2"},"reason":"Waiting for the new review"}}}`)
		reply, handled, err := svc.NodeRequest(ctx, "box", "mcp.call", wait)
		if result, ok := reply.(proto.ToolResult); err != nil || !handled || !ok || result.IsError {
			t.Fatalf("new wait was refused: handled=%v reply=%+v err=%v", handled, reply, err)
		}
		svc.NodeConnected(ctx, "box")
		synctest.Wait()
		if stage := readStage(); stage.Phase != wire.TaskPhaseWaiting || stage.WaitState == nil ||
			len(d.goal.Pauses()) < 2 || d.goal.Goal != wire.GoalSyncStatusPaused {
			t.Fatalf("a new external wait did not pause the goal: phase=%s wait=%+v sync=%+v", stage.Phase, stage.WaitState, d.goal.Calls())
		}
	})
}
