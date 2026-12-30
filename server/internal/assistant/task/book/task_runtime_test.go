package book

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReportedWaitRecoveryRequiresCurrentTurnEvidence(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	reason := "Wait until the observation window closes"
	task := Todo{Phase: assistantwire.TaskPhaseWaiting, RuntimeAt: now,
		WaitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate, Reason: reason}}
	reply := waitingCloseout(reason)
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"report after current prompt", []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Do the task", TS: now.Add(-time.Minute)}}, true},
		{"previous round declaration", []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Do more work", TS: now.Add(time.Minute)}}, false},
		{"latest prompt wins", []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Old round", TS: now.Add(-time.Minute)}, {Role: "user", Kind: proto.KindText, Text: "New round", TS: now.Add(time.Minute)}}, false},
		{"older transcript reaffirms wait", []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Do the task"}, {Role: "assistant", Kind: proto.KindText, Text: reply}}, true},
		{"no timestamp or current declaration", []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Do more work"}, {Role: "assistant", Kind: proto.KindText, Text: "Working on the next step"}}, false},
		{"different declaration", []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: waitingCloseout("A different dependency")}}, false},
		{"truncated declaration", []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: reply, FullSize: len(reply) + 10}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := task.WaitReportedInTurn(tc.items); got != tc.want {
				t.Fatalf("preserve wait=%t want=%t", got, tc.want)
			}
		})
	}
	task.Phase = assistantwire.TaskPhaseWorking
	if task.WaitReportedInTurn([]proto.Item{{Role: "assistant", Kind: proto.KindText, Text: reply}}) {
		t.Fatal("a non-waiting task was treated as a declared wait")
	}
}

func waitingCloseout(waiting string) string {
	return "<closeout status=\"blocked\" merged=\"no\" deployed=\"no\">\nwaiting: " + waiting + "\n</closeout>"
}
