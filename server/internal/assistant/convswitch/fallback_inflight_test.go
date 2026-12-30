package convswitch

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

func TestStateLimitFallbackInFlight(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		outcome string
		cont    bool
		done    bool
		want    bool
	}{
		{name: "ready blocks escalation", outcome: Ready, want: true},
		{name: "queued blocks escalation", outcome: Queued, want: true},
		{name: "switching blocks escalation", outcome: Switching, want: true},
		{name: "switched uncontinued blocks escalation", outcome: Switched, cont: false, want: true},
		{name: "switched continued allows escalation", outcome: Switched, cont: true, want: false},
		{name: "refused allows escalation", outcome: Refused, want: false},
		{name: "done allows escalation", outcome: Queued, done: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := ConversationSwitchState{
				Batches: []ConversationSwitchBatch{{
					ID:       "fb-1",
					Fallback: &ConversationSwitchFallback{ResetsAt: now.Add(time.Hour), Continued: tc.cont, Done: tc.done},
					Items:    []ConversationSwitchItem{{Machine: "srv-alias", ConversationID: "lead-1", Outcome: tc.outcome}},
				}},
			}
			same := func(a, b string) bool { return (a == "srv-alias" && b == "srv") || a == b }
			if got := StateLimitFallbackInFlight(state, "srv", "lead-1", same); got != tc.want {
				t.Fatalf("StateLimitFallbackInFlight = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLimitFallbackSnapshotAndCommitInterleave(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})

	inFlight, rev := c.LimitFallbackSnapshot(ctx, "server", "lead-1")
	if inFlight {
		t.Fatal("empty switch book reported fallback in flight")
	}
	if !c.LimitFallbackCommitAllowed(ctx, "server", "lead-1", rev) {
		t.Fatal("commit rejected before any concurrent switch")
	}

	// Deterministic interleave: a fallback batch commits Queued after the snapshot read.
	var state ConversationSwitchState
	batch := ConversationSwitchBatch{
		ID:        "fb-race",
		CreatedAt: time.Now().UTC(),
		Fallback:  &ConversationSwitchFallback{ResetsAt: time.Now().Add(time.Hour).UTC()},
		Items:     []ConversationSwitchItem{{Machine: "server", ConversationID: "lead-1", Outcome: Queued}},
	}
	if err := c.Submit(ctx, &state, batch); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	if c.LimitFallbackCommitAllowed(ctx, "server", "lead-1", rev) {
		t.Fatal("LimitFallbackCommitAllowed allowed escalation after concurrent Queued fallback commit")
	}
}
