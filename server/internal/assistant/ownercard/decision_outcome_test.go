package ownercard

import (
	"context"
	"testing"
)

// DecisionOutcome reports the settled state and whether the event that made
// the durable decision is the one asked about. A later event must not claim
// the first decision's reason.
func TestDecisionOutcomeWinnerEventAndReason(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch := createOwnerTestBatch(t, book, `{"body":"one"}`)

	first := validOwnerProof(batch.ID, "")
	first.EventID = "event-first"
	if _, err := book.Decide(ctx, first, false); err != nil {
		t.Fatal(err)
	}

	allow, settled, won, err := book.DecisionOutcome(ctx, batch.ID, "", "event-first")
	if err != nil || !settled || allow || !won {
		t.Fatalf("first event: allow=%v settled=%v won=%v err=%v", allow, settled, won, err)
	}
	if got := DenyMessage(allow, won, "first reason"); got != "first reason" {
		t.Fatalf("DenyMessage(first) = %q", got)
	}

	second := validOwnerProof(batch.ID, "")
	second.EventID = "event-second"
	allow, settled, won, err = book.DecisionOutcome(ctx, batch.ID, "", "event-second")
	if err != nil || !settled || allow || won {
		t.Fatalf("later event: allow=%v settled=%v won=%v err=%v", allow, settled, won, err)
	}
	if got := DenyMessage(allow, won, "later reason"); got != "" {
		t.Fatalf("DenyMessage(loser) = %q, want empty", got)
	}
}

func TestDecisionOutcomeItemScopedWinner(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch := createOwnerTestBatch(t, book, `{"body":"one"}`, `{"body":"two"}`)
	item := batch.Items[0]

	proof := validOwnerProof(batch.ID, item.ID)
	proof.EventID = "item-deny"
	if _, err := book.Decide(ctx, proof, false); err != nil {
		t.Fatal(err)
	}

	allow, settled, won, err := book.DecisionOutcome(ctx, batch.ID, item.ID, "item-deny")
	if err != nil || !settled || allow || !won {
		t.Fatalf("item decision: allow=%v settled=%v won=%v err=%v", allow, settled, won, err)
	}
	if got := DenyMessage(allow, won, "reason"); got != "reason" {
		t.Fatalf("DenyMessage = %q", got)
	}

	// Another event for the same item after it settled is not the winner.
	allow, settled, won, err = book.DecisionOutcome(ctx, batch.ID, item.ID, "other-event")
	if err != nil || !settled || allow || won {
		t.Fatalf("other event: allow=%v settled=%v won=%v err=%v", allow, settled, won, err)
	}
	if got := DenyMessage(allow, won, "other reason"); got != "" {
		t.Fatalf("DenyMessage = %q, want empty", got)
	}

	// An allow never carries a reason even for the winning event.
	grant := validOwnerProof(batch.ID, batch.Items[1].ID)
	grant.EventID = "item-allow"
	if _, err := book.Decide(ctx, grant, true); err != nil {
		t.Fatal(err)
	}
	allow, settled, won, err = book.DecisionOutcome(ctx, batch.ID, batch.Items[1].ID, "item-allow")
	if err != nil || !settled || !allow || !won {
		t.Fatalf("allow: allow=%v settled=%v won=%v err=%v", allow, settled, won, err)
	}
	if got := DenyMessage(allow, won, "ignored"); got != "" {
		t.Fatalf("DenyMessage on allow = %q, want empty", got)
	}
}

func TestDecisionOutcomePendingAndUnknown(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch := createOwnerTestBatch(t, book, `{"body":"one"}`)

	allow, settled, won, err := book.DecisionOutcome(ctx, batch.ID, batch.Items[0].ID, "e")
	if err != nil || settled || allow || won {
		t.Fatalf("pending item: allow=%v settled=%v won=%v err=%v", allow, settled, won, err)
	}

	_, _, _, err = book.DecisionOutcome(ctx, "oab_missing", "", "e")
	if err == nil {
		t.Fatal("missing batch must error")
	}
}

func TestDenyInstructionAppendsReason(t *testing.T) {
	if got := DenyInstruction(""); got != "The owner denied this exact batch. Do not execute any of its items." {
		t.Fatalf("no reason: %q", got)
	}
	if got := DenyInstruction("  use another file  "); got != "The owner denied this exact batch. Do not execute any of its items. Reason: use another file" {
		t.Fatalf("with reason: %q", got)
	}
}
