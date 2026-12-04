//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// workedTask is a started task whose Agent already answered, so the untouched-dispatch exemption
// (task_cancel_untouched.go) does not apply.
func workedTask(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newTaskService(t)
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	todo := startedTask(t, s, f)
	f.setItems(untouchedDispatchPrompt(t, s, todo),
		proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Here is what I found."})
	return s, f, todo
}

// An app or web page left on an Agent (a background tab, the task panel, another device) kept a to-do the owner
// asked to cancel open for as long as the page stayed: task_review refused with "the user is viewing Agent".
func TestMainConversationCancelIgnoresAnOpenPage(t *testing.T) {
	s, f, todo := workedTask(t)
	setTaskViewer(t, s, "box", "s1", true)
	got, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": reviewCancelled})
	if err != nil || !strings.Contains(got, "cancelled and closed") {
		t.Fatalf("cancellation with an open page: %q, %v", got, err)
	}
	after := todoNow(s, todo.ID)
	if after.DoneAt == nil || after.DoneBy != db.DoneByCancelled {
		t.Fatalf("to-do not cancelled: %+v", after)
	}
	// Closing does not stop the Agent: the open page still protects it from retirement.
	if len(f.retires()) != 0 {
		t.Fatalf("the cancellation retired the Agent: %v", f.retires())
	}
	if why := s.sessionActivityReason(context.Background(), "box", "s1", time.Now()); !strings.Contains(why, "viewing Agent") {
		t.Fatalf("retirement lost the viewer protection: %q", why)
	}
}

// A to-do without a supervision ledger, which the main conversation may still review, is cancelled the same way. Its
// first check made the open-page exemption like any other, but its write boundary rechecked without it until #18538
// handed the close the review's own exemption: the page the first check had let through refused the commit.
func TestMainConversationCancelOfALedgerlessTodoIgnoresAnOpenPage(t *testing.T) {
	s, f := newTaskService(t)
	todo := startedTask(t, s, f)
	if todo.Supervision != nil {
		t.Fatal("the fixture unexpectedly has a supervision ledger")
	}
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" }) // the main conversation reviews a task without a ledger
	f.setItems(untouchedDispatchPrompt(t, s, todo),
		proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Here is what I found."})
	agent := todo.Agents[0]
	setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)
	got, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": reviewCancelled})
	if err != nil || !strings.Contains(got, "cancelled and closed") {
		t.Fatalf("cancellation with an open page: %q, %v", got, err)
	}
	if after := todoNow(s, todo.ID); after.DoneAt == nil || after.DoneBy != db.DoneByCancelled {
		t.Fatalf("to-do not cancelled: %+v", after)
	}
	if len(f.retires()) != 0 {
		t.Fatalf("the cancellation retired the Agent: %v", f.retires())
	}
	// What the owner did still holds it at the write boundary: TestTaskReviewLateOwnerActivityCommitsNothing
	// (no ledger/cancelled/message/closure).
}

func TestMainConversationCancelOnlyHoldsForRecentOwnerInput(t *testing.T) {
	for _, activity := range []string{"message", "read"} {
		t.Run(activity, func(t *testing.T) {
			s, f, todo := workedTask(t)
			ctx := context.Background()
			setTaskViewer(t, s, "box", "s1", true)
			if activity == "message" {
				s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
			} else {
				s.markSeen(ctx, "box", "s1")
			}
			_, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": reviewCancelled})
			if activity == "message" {
				if err == nil || !strings.Contains(err.Error(), "cannot be closed") || todoNow(s, todo.ID).DoneAt != nil {
					t.Fatalf("owner input did not hold the cancellation: %v", err)
				}
			} else if err != nil || todoNow(s, todo.ID).DoneBy != db.DoneByCancelled {
				t.Fatalf("reading the Agent held the cancellation: %v", err)
			}
			if len(f.retires()) != 0 {
				t.Fatalf("cancellation retired the Agent: %v", f.retires())
			}
		})
	}
}

// The exemption drops only the open page; every other close (acceptance, automatic closes, the background
// supervisor) still waits for it (TestTaskReviewRefusesOwnerActivityWithoutSideEffects, accepted/view).
func TestTaskCloseExemptionDropsOnlyTheOpenPage(t *testing.T) {
	s, _, todo := workedTask(t)
	setTaskViewer(t, s, "box", "s1", true)
	if err := s.taskCloseActivityErrorExcept(context.Background(), todo, time.Now(), taskCloseExempt{}); err == nil ||
		!strings.Contains(err.Error(), "viewing") {
		t.Fatalf("an open page no longer holds an ordinary close: %v", err)
	}
	if err := s.taskCloseActivityErrorExcept(context.Background(), todo, time.Now(), taskCloseExempt{viewers: true}); err != nil {
		t.Fatalf("the viewer exemption still holds: %v", err)
	}
}
