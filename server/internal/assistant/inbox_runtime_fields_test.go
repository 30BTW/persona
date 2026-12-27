//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Undoing a failed write gives back what the row holds, and the row holds nothing of what only this process knows:
// the item keeps that as it is now, a changed Last drops the events captured for it, and the agent starts it over
// but for the count of its notes, which the write remembers.
func TestInboxRollbackLeavesRuntimeFields(t *testing.T) {
	for _, moved := range []bool{false, true} {
		it := &InboxItem{ID: "event", Title: "stored", Last: "1", Agent: &InboxAgent{State: AgentRunning},
			SuggestionAttempts: []*InboxSuggestionAttempt{{Version: 1, Status: suggestionSending}}}
		a, at := it.Agent, it.SuggestionAttempts[0]
		a.UndoNotesTold(3)
		a.HoldForRetry()
		a.SignalUpTo(2, "1")
		w := beginWrite(it)

		it.Title, a.State = "changed", AgentFailed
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
		(&inboxBook{}).restore(w)

		if it.Title != "stored" || it.Last != "1" || it.Agent != a || a.State != AgentRunning {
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
		if a.SavingRetry() || count != 0 || signaled != "" || held || watermark {
			t.Errorf("moved %v: the agent kept runtime state: %+v", moved, a)
		}
		approved, _ := at.Approved()
		_, _, _, _, frozen := at.FrozenTransport()
		if it.SuggestionAttempts[0] != at || !at.Sending() || approved != "hash" || !frozen {
			t.Errorf("moved %v: the undo replaced the attempt a sender holds: %+v", moved, it.SuggestionAttempts[0])
		}
	}
}

// The bytes of inbox.item for the item with every stored field set.
func TestInboxItemJSONBytes(t *testing.T) {
	stored, err := os.ReadFile(filepath.Join("inbox", "record", "testdata", "item_bytes", "filled_stored.json"))
	if err != nil {
		t.Fatal(err)
	}
	it := &InboxItem{}
	if err := json.Unmarshal(stored, it); err != nil {
		t.Fatal(err)
	}
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	h.Service.inbox.publishItem(it.ID, it)
	h.Service.inbox.mu.Unlock()
	raw, ok := h.Service.InboxItemJSON(context.Background(), it.ID)
	if !ok {
		t.Fatal("no such item")
	}
	var got bytes.Buffer
	if err := json.Indent(&got, raw, "", " "); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "inbox_item_json.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, append(got.Bytes(), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got.Bytes(), '\n'), want) {
		t.Fatalf("inbox.item changed: %d bytes, want %d", got.Len()+1, len(want))
	}
}
