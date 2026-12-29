package convworkapply_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisedConversationTurn(t *testing.T) {
	now := time.Now()
	var cache convworkapply.Cache
	run := channel.Run{Channel: "example", ReplyTo: "request", MachineID: "host", SessionID: "parent", Seen: true}
	active := fact{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseWorking}
	failed := fact{origin: "parent", supervisor: "parent", doneAt: &now, startError: "failed"}
	canceled := fact{origin: "parent", supervisor: "parent", doneAt: &now, cancelledAt: &now, startError: "failed"}
	completed := fact{origin: "parent", supervisor: "parent", doneAt: &now, phase: assistantwire.TaskPhaseDone}
	for i, tc := range []struct {
		name    string
		facts   []fact
		phase   string
		waiting bool
	}{
		{"ordinary", nil, "done", false},
		{"dispatched", []fact{active}, "working", false},
		{"failed launch awaiting remedy", []fact{failed}, "working", true},
		{"failure and canceled sibling", []fact{failed, canceled}, "working", true},
		{"active wins over failed launch", []fact{active, failed}, "working", false},
		{"failure before active launch", []fact{failed, active}, "working", false},
		{"failed launch canceled by review", []fact{{supervisor: "parent", doneAt: &now, startError: "failed", supervision: "cancelled"}}, "done", false},
		{"failed launch accepted", []fact{{supervisor: "parent", doneAt: &now, startError: "failed", supervision: "accepted"}}, "done", false},
		{"failed launch canceled by marker", []fact{{supervisor: "parent", doneAt: &now, startError: "failed", doneBy: "cancelled"}}, "done", false},
		{"unsupervised failure", []fact{{origin: "parent", doneAt: &now, startError: "failed"}}, "done", false},
		{"failed attempt canceled", []fact{canceled, active}, "working", false},
		{"cancellation after live task", []fact{active, canceled}, "working", false},
		{"preparing", []fact{{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhasePreparing}}, "working", false},
		{"reported but awaiting review", []fact{{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseDone, supervision: "pending_review"}}, "working", false},
		{"review", []fact{{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseReviewing}}, "working", false},
		{"waiting", []fact{{origin: "parent", supervisor: "parent", phase: assistantwire.TaskPhaseWaiting, waitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal}}}, "working", true},
		{"owner decision", []fact{{origin: "parent", supervisor: "parent", supervision: "needs_user"}}, "working", true},
		{"active and parked", []fact{active, {origin: "parent", supervisor: "parent", supervision: "parked"}}, "working", false},
		{"finished", []fact{completed, canceled}, "done", false},
		{"all canceled", []fact{canceled}, "done", false},
		{"plain todo", []fact{{origin: "parent"}}, "done", false},
		{"handed off", []fact{{origin: "parent", supervisor: "another"}}, "done", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := sourceOfFacts(tc.facts)
			gen := uint64(i + 1)
			work := cache.TodoWorkAt(now, gen, src)
			if pending := cache.Supervising("parent", gen, nil); pending != (tc.phase == "working") {
				t.Fatalf("channel work pending = %t, expected conversation phase %s", pending, tc.phase)
			}
			rows := []proto.Session{{Assistant: true, MachineID: "host", SessionID: "parent", Status: proto.StatusDone, State: proto.StateUnread}}
			cache.DecorateAt(rows, now, gen, src, nil)
			fleetinventory.ProjectSupervision(rows, work, nil)
			fleetcountadapt.AttachViews(rows, func(*proto.Session) bool { return false }, nil)
			row := rows[0]
			if v := row.View(); v == nil || string(v.Phase) != tc.phase || row.BackgroundWaiting != tc.waiting || row.BackgroundWorking != (tc.phase == "working") {
				t.Fatalf("view=%+v state=%s background=%v waiting=%v", v, row.State, row.BackgroundWorking, row.BackgroundWaiting)
			}
			if channel.Working(row) || channel.Background(row) != 0 || row.Status != proto.StatusDone {
				t.Fatal("supervision must not occupy the runtime or authorize reading another turn")
			}
			if result := run.Decide(channel.Reading{Answer: "Progress"}, channel.Look{Exists: true, Now: now, Working: channel.Working(row), Background: channel.Background(row)}); result == nil || result.Held || result.Answer != "Progress" {
				t.Fatalf("turn receipt = %+v", result)
			}
		})
	}
}
