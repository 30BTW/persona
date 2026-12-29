package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func timedOutLookingItem(id, machine, session, turn string, started time.Time) *item {
	return &item{
		ID:     id,
		Source: "chat",
		Title:  "Timed out item " + id,
		Last:   "m1",
		Tier:   record.TierAction,
		Agent: &record.InboxAgent{
			State:          record.AgentRunning,
			MachineID:      machine,
			SessionID:      session,
			ProcessingTurn: turn,
			Of:             "m1",
			StartedAt:      &started,
		},
		Handling: &assistantwire.InboxHandling{
			Owner:     "assistant",
			State:     record.HandlingLooking,
			MachineID: machine,
			SessionID: session,
		},
	}
}

func TestSweepTurnsTimeoutCleanupCommitAndRollback(t *testing.T) {
	now := time.Now().UTC()
	started := now.Add(-20 * time.Minute)
	it := timedOutLookingItem("a", "m1", "twin-1", "turn-1", started)
	b, _, st := loaded(t, it)

	judgeTimeout := func(tr Turn) (*TurnEnd, *Write) {
		end := TurnTimedOut("timed out", tr.FromWaiting())
		return &end, nil
	}

	// Failed store write must roll back to HandlingLooking and emit ZERO cleanup targets.
	st.put = func(context.Context, string, []byte) error { return errDown }
	notices, timeouts := b.SweepTurns(t.Context(), now, now.Add(-5*time.Minute), judgeTimeout)
	if len(notices) != 0 || len(timeouts) != 0 {
		t.Fatalf("failed store write emitted notices=%v timeouts=%v", notices, timeouts)
	}
	if it.Handling.State != record.HandlingLooking {
		t.Fatalf("failed write did not roll back Handling.State=%q", it.Handling.State)
	}

	// Once persistence succeeds, item commits HandlingFailed and emits the exact TimeoutTurnTarget.
	st.put = nil
	notices, timeouts = b.SweepTurns(t.Context(), now, now.Add(-5*time.Minute), judgeTimeout)
	if len(notices) != 0 || len(timeouts) != 1 {
		t.Fatalf("committed timeout emitted notices=%v timeouts=%+v", notices, timeouts)
	}
	got := timeouts[0]
	if got.ItemID() != "a" || got.Turn() != "turn-1" || got.Machine() != "m1" || got.Session() != "twin-1" {
		t.Fatalf("unexpected TimeoutTurnTarget: %+v", got)
	}
	if it.Handling.State != record.HandlingFailed || it.Agent.SessionID != "twin-1" {
		t.Fatalf("expected HandlingFailed with preserved session, got state=%q session=%q", it.Handling.State, it.Agent.SessionID)
	}
	if !b.TimedOutTurnStillFailed("a", "turn-1", "m1", "twin-1") {
		t.Fatal("TimedOutTurnStillFailed must be true immediately after committed timeout")
	}
}

func TestSweepTurnsPreservesSuggestionWaitingAndSettledBranches(t *testing.T) {
	now := time.Now().UTC()
	started := now.Add(-20 * time.Minute)

	// 1. Existing Suggestion != nil -> transitions to HandlingDone and emits ZERO timeout cleanups.
	withSuggestion := timedOutLookingItem("with-sug", "m1", "twin-sug", "turn-sug", started)
	withSuggestion.Suggestion = &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Text: "Standing draft"}

	// 2. FromWaiting (Back == HandlingWaiting) -> returns to HandlingWaiting and emits ZERO timeout cleanups.
	fromWaiting := timedOutLookingItem("from-wait", "m1", "twin-wait", "turn-wait", started)
	fromWaiting.Agent.Back = record.HandlingWaiting

	// 3. Settled non-timeout failure -> transitions to HandlingFailed and emits ZERO timeout cleanups.
	settledFail := timedOutLookingItem("settled-fail", "m1", "twin-settled", "turn-settled", started)

	b, _, _ := loaded(t, withSuggestion, fromWaiting, settledFail)
	_, timeouts := b.SweepTurns(t.Context(), now, now.Add(-5*time.Minute), func(tr Turn) (*TurnEnd, *Write) {
		_, sid := tr.Conversation()
		if sid == "twin-settled" {
			end := TurnFailed("ended without suggestion", false, false, true)
			return &end, nil
		}
		end := TurnTimedOut("timed out", tr.FromWaiting())
		return &end, nil
	})
	if len(timeouts) != 0 {
		t.Fatalf("preserved/settled branches must emit zero timeout cleanups, got %+v", timeouts)
	}
	if withSuggestion.Handling.State != record.HandlingDone || withSuggestion.Suggestion == nil {
		t.Fatalf("existing suggestion branch broken: state=%q suggestion=%+v", withSuggestion.Handling.State, withSuggestion.Suggestion)
	}
	if fromWaiting.Handling.State != record.HandlingWaiting {
		t.Fatalf("FromWaiting branch broken: state=%q", fromWaiting.Handling.State)
	}
	if settledFail.Handling.State != record.HandlingFailed {
		t.Fatalf("settled failure branch broken: state=%q", settledFail.Handling.State)
	}
}

func TestTimedOutTurnStillFailedGuards(t *testing.T) {
	now := time.Now().UTC()
	started := now.Add(-20 * time.Minute)
	it := timedOutLookingItem("a", "m1", "twin-1", "turn-1", started)
	b, _, _ := loaded(t, it)

	_, timeouts := b.SweepTurns(t.Context(), now, now.Add(-5*time.Minute), func(tr Turn) (*TurnEnd, *Write) {
		end := TurnTimedOut("timed out", false)
		return &end, nil
	})
	if len(timeouts) != 1 || !b.TimedOutTurnStillFailed("a", "turn-1", "m1", "twin-1") {
		t.Fatalf("expected active timed-out guard, timeouts=%+v", timeouts)
	}
	if b.TimedOutTurnStillFailed("", "turn-1", "m1", "twin-1") || b.TimedOutTurnStillFailed("a", "turn-1", "m1", "") {
		t.Fatal("empty id/session must fail closed")
	}
	if b.TimedOutTurnStillFailed("a", "turn-other", "m1", "twin-1") {
		t.Fatal("mismatched turn must fail closed")
	}

	// Another open item owning the same session must veto cleanup.
	other := timedOutLookingItem("b", "m1", "twin-1", "turn-other", now)
	b.mu.Lock()
	b.Publish("b", other)
	b.mu.Unlock()
	if b.TimedOutTurnStillFailed("a", "turn-1", "m1", "twin-1") {
		t.Fatal("shared session owned by another open item must veto cleanup")
	}
	b.mu.Lock()
	b.Drop("b")
	b.mu.Unlock()
	if !b.TimedOutTurnStillFailed("a", "turn-1", "m1", "twin-1") {
		t.Fatal("expected guard to recover once unrelated item dropped")
	}

	// Retry moves the item out of HandlingFailed with a fresh ProcessingTurn -> veto cleanup!
	if _, err := b.Retry(t.Context(), "a", true, record.ReplyPolicySpec{}, now.Add(time.Second)); err != nil {
		t.Fatalf("Retry failed: %v", err)
	}
	if b.TimedOutTurnStillFailed("a", "turn-1", "m1", "twin-1") {
		t.Fatal("retried item must veto stale timeout cleanup")
	}
}
