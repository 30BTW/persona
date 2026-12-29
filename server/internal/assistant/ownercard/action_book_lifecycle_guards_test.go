package ownercard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestDecideOnStoppedBatchMarksLateApprovalStoppedNotGranted(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)

	const item0Input = `{"action":"set","key":"alpha","value":1}`
	const item1Input = `{"action":"set","key":"beta","value":2}`
	batch1, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{
		{Tool: "persona_settings", Input: json.RawMessage(item0Input)},
		{Tool: "persona_settings", Input: json.RawMessage(item1Input)},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Approve only item 0, execute it, and record a failure that stops batch 1 while item 1 is still pending.
	p0 := validOwnerProof(batch1.ID, batch1.Items[0].ID)
	p0.EventID = "evt-grant-0"
	if _, err := book.Decide(ctx, p0, true); err != nil {
		t.Fatal(err)
	}
	exec0, err := book.ConsumeBuiltin(ctx, batch1.MachineID, batch1.SessionID, batch1.Items[0].Tool, json.RawMessage(batch1.Items[0].Canonical))
	if err != nil || exec0 == nil {
		t.Fatalf("consume item 0: exec=%+v err=%v", exec0, err)
	}
	if _, err := book.FinishBuiltin(ctx, *exec0, errors.New("apply failed"), false); err != nil {
		t.Fatal(err)
	}

	// Owner later approves item 1 on the already-stopped batch.
	p1 := validOwnerProof(batch1.ID, batch1.Items[1].ID)
	p1.EventID = "evt-grant-1-late"
	res, err := book.Decide(ctx, p1, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ItemIDs) != 0 {
		t.Fatalf("late approval on stopped batch returned runnable ItemIDs=%v, want empty", res.ItemIDs)
	}

	stored, found, err := book.Batch(ctx, batch1.ID)
	if err != nil || !found {
		t.Fatalf("read batch1: found=%v err=%v", found, err)
	}
	if stored.Items[1].State != ActionStopped || stored.Items[1].Outcome != "stopped" {
		t.Fatalf("late-approved item on stopped batch has state=%q outcome=%q, want stopped/stopped", stored.Items[1].State, stored.Items[1].Outcome)
	}
	if ownerActionBatchActive(stored) {
		t.Fatal("stopped batch with all items decided must not stay active forever")
	}
	allow, settled, _, err := book.ProposalOutcome(ctx, batch1.ID, batch1.Items[1].ID)
	if err != nil || !settled || !allow {
		t.Fatalf("ProposalOutcome(late-approved stopped item) = (allow=%v, settled=%v, err=%v), want (true, true, nil)", allow, settled, err)
	}
	if instr := ApprovedInstructions(stored); strings.Contains(instr, batch1.Items[1].ID) {
		t.Fatalf("ApprovedInstructions listed stopped item %s as executable:\n%s", batch1.Items[1].ID, instr)
	}

	// A fresh batch granting the same operation must execute cleanly instead of being blocked by stopped batch 1.
	batch2, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{
		{Tool: "persona_settings", Input: json.RawMessage(item1Input)},
	})
	if err != nil {
		t.Fatal(err)
	}
	p2 := validOwnerProof(batch2.ID, "")
	p2.EventID = "evt-grant-batch2"
	if _, err := book.Decide(ctx, p2, true); err != nil {
		t.Fatal(err)
	}
	exec2, err := book.ConsumeBuiltin(ctx, batch2.MachineID, batch2.SessionID, batch2.Items[0].Tool, json.RawMessage(batch2.Items[0].Canonical))
	if err != nil || exec2 == nil || exec2.BatchID != batch2.ID {
		t.Fatalf("fresh batch2 grant blocked by stopped batch1: exec=%+v err=%v", exec2, err)
	}
}

func TestConsumeBuiltinSkipsOlderBlockedBatchForFreshReadyGrant(t *testing.T) {
	const itemA = `{"action":"set","key":"first","value":1}`
	const itemB = `{"action":"set","key":"second","value":2}`

	t.Run("order_blocked_earlier_batch", func(t *testing.T) {
		ctx := context.Background()
		book, _ := newOwnerActionTestBook(t)
		batch1, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{
			{Tool: "persona_settings", Input: json.RawMessage(itemA)},
			{Tool: "persona_settings", Input: json.RawMessage(itemB)},
		})
		if err != nil {
			t.Fatal(err)
		}
		p1 := validOwnerProof(batch1.ID, "")
		p1.EventID = "evt-b1"
		if _, err := book.Decide(ctx, p1, true); err != nil {
			t.Fatal(err)
		}

		batch2, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{
			{Tool: "persona_settings", Input: json.RawMessage(itemB)},
		})
		if err != nil {
			t.Fatal(err)
		}
		p2 := validOwnerProof(batch2.ID, "")
		p2.EventID = "evt-b2"
		if _, err := book.Decide(ctx, p2, true); err != nil {
			t.Fatal(err)
		}

		// Calling itemB must consume batch2's ready grant instead of failing on batch1's ordering check.
		exec, err := book.ConsumeBuiltin(ctx, "machine-1", "session-1", "persona_settings", json.RawMessage(itemB))
		if err != nil || exec == nil || exec.BatchID != batch2.ID {
			t.Fatalf("ConsumeBuiltin(itemB) = (exec=%+v, err=%v), want batch %s", exec, err, batch2.ID)
		}

		// Once batch2 is consumed, a second call for itemB must still fail closed on batch1's ordering check.
		if exec2, err := book.ConsumeBuiltin(ctx, "machine-1", "session-1", "persona_settings", json.RawMessage(itemB)); err == nil || exec2 != nil {
			t.Fatalf("second ConsumeBuiltin(itemB) = (exec=%+v, err=%v), want ordering error", exec2, err)
		}
	})

	t.Run("legacy_persisted_stopped_batch_with_granted_item", func(t *testing.T) {
		ctx := context.Background()
		book, _ := newOwnerActionTestBook(t)
		batch1, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{
			{Tool: "persona_settings", Input: json.RawMessage(itemA)},
			{Tool: "persona_settings", Input: json.RawMessage(itemB)},
		})
		if err != nil {
			t.Fatal(err)
		}
		// Simulate a legacy persisted stopped batch that still holds a zombie ActionGranted item.
		batch1.FailedItem = batch1.Items[0].ID
		batch1.Failure = "legacy failure"
		batch1.Items[0].State = ActionConsumed
		batch1.Items[0].Outcome = "failed"
		batch1.Items[1].State = ActionGranted
		if err := book.putForTest(ctx, batch1); err != nil {
			t.Fatal(err)
		}

		batch2, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{
			{Tool: "persona_settings", Input: json.RawMessage(itemB)},
		})
		if err != nil {
			t.Fatal(err)
		}
		p2 := validOwnerProof(batch2.ID, "")
		p2.EventID = "evt-b2"
		if _, err := book.Decide(ctx, p2, true); err != nil {
			t.Fatal(err)
		}

		exec, err := book.ConsumeBuiltin(ctx, "machine-1", "session-1", "persona_settings", json.RawMessage(itemB))
		if err != nil || exec == nil || exec.BatchID != batch2.ID {
			t.Fatalf("ConsumeBuiltin(itemB) with legacy stopped batch1 = (exec=%+v, err=%v), want batch %s", exec, err, batch2.ID)
		}

		// With batch2 consumed, another attempt must still report batch1's stopped error.
		if exec2, err := book.ConsumeBuiltin(ctx, "machine-1", "session-1", "persona_settings", json.RawMessage(itemB)); err == nil || exec2 != nil {
			t.Fatalf("second ConsumeBuiltin(itemB) = (exec=%+v, err=%v), want stopped error", exec2, err)
		}
	})
}

func TestPruneRetainsReplayProtectionForNoOpDecisionEventsOnKeptBatches(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)

	batch1 := createOwnerTestBatch(t, book, `{"body":"first"}`)
	if err := book.CancelNonpersistentPending(ctx); err != nil {
		t.Fatal(err)
	}

	// A late owner reply targets cancelled batch1: no item changes state, but the event ID must remain bound to batch1.
	late := validOwnerProof(batch1.ID, "")
	late.EventID = "evt-late-noop"
	if _, err := book.Decide(ctx, late, true); err != nil {
		t.Fatal(err)
	}

	// Creating batch2 invokes pruneOwnerActionDocument while batch1 is still retained.
	batch2 := createOwnerTestBatch(t, book, `{"body":"second"}`)

	// Replaying the same event ID against batch2 must fail closed with ErrOwnerActionProof.
	replay := validOwnerProof(batch2.ID, "")
	replay.EventID = late.EventID
	if _, err := book.Decide(ctx, replay, true); !errors.Is(err, ErrOwnerActionProof) {
		t.Fatalf("replayed no-op decision event after prune returned err=%v, want ErrOwnerActionProof", err)
	}
	granted, err := book.Consume(ctx, batch2.MachineID, batch2.SessionID, "mail_send", json.RawMessage(batch2.Items[0].Canonical))
	if err != nil || granted {
		t.Fatalf("replayed event granted batch2: granted=%v err=%v", granted, err)
	}
}

func TestRapidActionBookStoppedBatchAndFreshGrantInvariants(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "80")
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		book, _ := newOwnerActionTestBook(t)
		n := rapid.IntRange(2, 4).Draw(rt, "items")
		drafts := make([]ActionDraft, n)
		for i := range n {
			drafts[i] = ActionDraft{
				Tool:  "persona_settings",
				Input: json.RawMessage(fmt.Sprintf(`{"action":"set","key":"k%d","value":%d}`, i, i)),
			}
		}
		batch1, err := book.Create(ctx, "machine-1", "session-1", drafts)
		if err != nil {
			rt.Fatal(err)
		}

		// Approve item 0 and fail it immediately, leaving items 1..n-1 pending (or some pre-approved).
		eventSeq := 0
		nextProof := func(batchID, itemID string) ReplyProof {
			eventSeq++
			p := validOwnerProof(batchID, itemID)
			p.EventID = fmt.Sprintf("evt-%d", eventSeq)
			return p
		}
		if _, err := book.Decide(ctx, nextProof(batch1.ID, batch1.Items[0].ID), true); err != nil {
			rt.Fatal(err)
		}
		for i := 1; i < n; i++ {
			if rapid.Bool().Draw(rt, fmt.Sprintf("pre_decide_%d", i)) {
				allow := rapid.Bool().Draw(rt, fmt.Sprintf("pre_allow_%d", i))
				if _, err := book.Decide(ctx, nextProof(batch1.ID, batch1.Items[i].ID), allow); err != nil {
					rt.Fatal(err)
				}
			}
		}
		exec0, err := book.ConsumeBuiltin(ctx, batch1.MachineID, batch1.SessionID, batch1.Items[0].Tool, json.RawMessage(batch1.Items[0].Canonical))
		if err != nil || exec0 == nil {
			rt.Fatalf("consume item 0: exec=%+v err=%v", exec0, err)
		}
		if _, err := book.FinishBuiltin(ctx, *exec0, errors.New("boom"), false); err != nil {
			rt.Fatal(err)
		}

		// Decide every remaining pending item after batch1 has stopped.
		for i := 1; i < n; i++ {
			allow := rapid.Bool().Draw(rt, fmt.Sprintf("post_allow_%d", i))
			res, err := book.Decide(ctx, nextProof(batch1.ID, batch1.Items[i].ID), allow)
			if err != nil {
				rt.Fatal(err)
			}
			if len(res.ItemIDs) != 0 {
				rt.Fatalf("stopped batch issued new runnable grant %v", res.ItemIDs)
			}
		}

		stored, found, err := book.Batch(ctx, batch1.ID)
		if err != nil || !found {
			rt.Fatalf("read batch1: found=%v err=%v", found, err)
		}
		if ownerActionBatchActive(stored) {
			rt.Fatalf("fully decided stopped batch remained active: %+v", stored.Items)
		}
		for _, item := range stored.Items {
			if item.State == ActionGranted {
				rt.Fatalf("stopped batch retained ActionGranted item %s", item.ID)
			}
		}

		// A fresh single-item replacement batch for any item in batch1 must succeed.
		pick := rapid.IntRange(1, n-1).Draw(rt, "replacement_idx")
		fresh, err := book.Create(ctx, "machine-1", "session-1", []ActionDraft{drafts[pick]})
		if err != nil {
			rt.Fatal(err)
		}
		if _, err := book.Decide(ctx, nextProof(fresh.ID, ""), true); err != nil {
			rt.Fatal(err)
		}
		execFresh, err := book.ConsumeBuiltin(ctx, fresh.MachineID, fresh.SessionID, fresh.Items[0].Tool, json.RawMessage(fresh.Items[0].Canonical))
		if err != nil || execFresh == nil || execFresh.BatchID != fresh.ID {
			rt.Fatalf("fresh replacement batch %s blocked: exec=%+v err=%v", fresh.ID, execFresh, err)
		}
	})
}
