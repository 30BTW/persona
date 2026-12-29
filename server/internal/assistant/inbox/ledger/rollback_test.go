package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Undoing a failed write gives back what the row holds, and the row holds nothing of what only this process knows:
// the item keeps that as it is now, a changed Last drops the events captured for it, and the agent starts it over but
// for the count of its notes and, while its task and conversation are the same, the supervisor cursor the row does
// not store (#43790).
func TestInboxRollbackLeavesRuntimeFields(t *testing.T) {
	for _, moved := range []bool{false, true} {
		it := &item{ID: "event", Title: "stored", Last: "1", Agent: &record.InboxAgent{State: record.AgentRunning},
			SuggestionAttempts: []*record.InboxSuggestionAttempt{{Version: 1, Status: record.SuggestionSending}}}
		a, at := it.Agent, it.SuggestionAttempts[0]
		a.UndoNotesTold(3)
		a.HoldForRetry()
		a.SignalUpTo(2, "1")
		w := BeginWrite(it)

		it.Title, a.State = "changed", record.AgentFailed
		last := it.Last
		if moved {
			last = "2"
		}
		it.CaptureMoves([]assistantwire.ExternalInboxEvent{{Key: "k"}})
		it.Last = "1" // the undo gives it back: the text kept for it is read below
		it.KeepNewestText("text", true)
		it.Last = last
		serial := it.BeginReplyClassification()
		it.MarkReceived()
		a.UndoNotesTold(9)
		a.DeliveryFailed(time.Unix(1, 0))
		a.BeginTurnDraft("", 4, true)
		at.SenderStarted()
		at.BindApproval("hash", "", "", 0)
		at.FreezeTransport("send", "", nil, "")
		(&Book{}).Restore(w)

		if it.Title != "stored" || it.Last != "1" || it.Agent != a || a.State != record.AgentRunning {
			t.Fatalf("moved %v: the stored fields did not come back: %+v, agent %+v", moved, it, a)
		}
		if kept := len(it.CapturedMoves()) == 1 && it.CheckingRoute(); kept == moved {
			t.Errorf("moved %v: captured events kept: %v", moved, kept)
		}
		if it.NewestText() != "text" || !it.NewestMentionsOwner() || !it.IsNewestClassification(serial) || !it.TakeReceived() {
			t.Errorf("moved %v: the undo touched what only this process knows: %+v", moved, it)
		}
		if a.NotesTold() != 3 {
			t.Errorf("moved %v: %d notes counted, want the 3 before the change", moved, a.NotesTold())
		}
		count, signaled := a.Signaled()
		_, held := a.DeliveryHeldUntil()
		_, watermark := a.TurnDraftSeq()
		if a.SavingRetry() || count != 2 || signaled != "1" || held || watermark {
			t.Errorf("moved %v: the agent kept runtime state: %+v", moved, a)
		}
		approved, _ := at.Approved()
		_, _, _, _, frozen := at.FrozenTransport()
		if it.SuggestionAttempts[0] != at || !at.Sending() || approved != "hash" || !frozen {
			t.Errorf("moved %v: the undo replaced the attempt a sender holds: %+v", moved, it.SuggestionAttempts[0])
		}
	}
}

// A write whose row fails is undone only while the item is still what the write left: a second change of the same value
// has a mark of its own, and its save writes the row.
func TestAFailedWriteIsUndoneUnlessTheItemMovedOn(t *testing.T) {
	for _, moved := range []bool{false, true} {
		it := &item{ID: "item", Title: "stored", UpdatedAt: time.Now()}
		b, h, st := loaded(t, it)
		b.mu.Lock()
		w := BeginWrite(it)
		it.Title = "changed"
		noted := false
		w.WhenSaved(func() { noted = true })
		b.Settle(w)
		b.mu.Unlock()
		st.put = func(context.Context, string, []byte) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			if moved {
				b.Touched(it.ID) // the same words set again by someone else
			}
			return errDown
		}
		failed := b.SaveWrites(t.Context(), []*Write{w}, "a change")
		if !failed["item"] || w.Undone() == moved || (it.Title == "stored") == moved || noted || len(h.changed) != 0 {
			t.Errorf("moved %v: failed %v, undone %v, title %q, noted %v, announced %v", moved, failed, w.Undone(), it.Title, noted, h.changed)
		}
		st.put = nil
		if failed := b.SaveWrites(t.Context(), []*Write{w}, "a change"); len(failed) != 0 || !noted {
			t.Errorf("moved %v: the next save: failed %v, noted %v", moved, failed, noted)
		}
	}
}

// What a save does once the store has answered (take back what failed, publish what was stored) is over before the next
// save may start: a save let in earlier would store the change that is about to be undone.
func TestAnUndoRunsBeforeTheNextSave(t *testing.T) {
	for _, down := range []error{nil, errDown} {
		it := &item{ID: "item", Title: "stored", UpdatedAt: time.Now()}
		b, _, st := loaded(t, it)
		st.put, st.batch = func(context.Context, string, []byte) error { return down }, down
		ran := 0
		undo := func(failed map[string]bool) {
			ran++
			if failed["item"] != (down != nil) {
				t.Errorf("%v: told of %v", down, failed)
			}
			if b.saving.TryLock() {
				b.saving.Unlock()
				t.Errorf("%v: another save could start before the undo", down)
			}
			if b.mu.TryLock() {
				b.mu.Unlock()
				t.Errorf("%v: the undo ran without the items", down)
			}
		}
		b.SaveUndo(t.Context(), []*item{it}, undo)
		b.holdSaves()
		b.saveMerged(t.Context(), []*item{it}, map[string]item{"item": *it}, undo)
		if ran != 2 {
			t.Errorf("%v: the undo ran %d times, want once a save", down, ran)
		}
	}
}

// A failed save that leaves the task and handling conversation alone keeps the supervisor cursor another path
// advanced meanwhile, so the same message is not signalled again; a write that changes the task does not put it back.
func TestAFailedWriteKeepsTheSignalCursorUnlessTheTaskChanged(t *testing.T) {
	for _, changed := range []bool{false, true} {
		it := &item{ID: "item", Title: "stored", UpdatedAt: time.Now(),
			Agent: &record.InboxAgent{State: record.AgentQueued, TodoID: "task-1", SessionID: "conv-1"}}
		b, _, st := loaded(t, it)
		b.mu.Lock()
		w := BeginWrite(it)
		it.Title = "path moved"
		if changed {
			it.Agent.TodoID = "task-2"
		}
		it.Agent.SignalUpTo(4, "2") // NewsOf on another path counted the news meanwhile
		b.Settle(w)
		b.mu.Unlock()
		st.put = func(context.Context, string, []byte) error { return errDown }
		if failed := b.SaveWrites(t.Context(), []*Write{w}, "a change"); !failed["item"] || !w.Undone() {
			t.Fatalf("changed=%v: failed=%v undone=%v", changed, failed, w.Undone())
		}
		count, last := it.Agent.Signaled()
		if changed {
			if count != 0 || last != "" || it.Agent.TodoID != "task-1" {
				t.Errorf("task changed: cursor %d/%q and todo %q, want the snapshot without the cursor", count, last, it.Agent.TodoID)
			}
		} else if count != 4 || last != "2" || it.Agent.TodoID != "task-1" || it.Agent.SessionID != "conv-1" {
			t.Errorf("same task and conversation: cursor %d/%q todo %q session %q", count, last, it.Agent.TodoID, it.Agent.SessionID)
		}
	}
}
