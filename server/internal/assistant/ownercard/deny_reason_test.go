package ownercard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func newDenyReasonStore(t *testing.T) *platformtest.MemStore {
	t.Helper()
	return &platformtest.MemStore{}
}

func createBatchWithStore(t *testing.T, st *platformtest.MemStore, book *ActionBook, inputs ...string) ActionBatch {
	t.Helper()
	drafts := make([]ActionDraft, len(inputs))
	for i, input := range inputs {
		drafts[i] = ActionDraft{Tool: "mail_send", Input: json.RawMessage(input)}
	}
	batch, err := book.Create(context.Background(), "machine-1", "session-1", drafts)
	if err != nil {
		t.Fatalf("create batch: %v", err)
	}
	return batch
}

func denyProof(batch, item, event, reason string) ReplyProof {
	p := validOwnerProof(batch, item)
	p.EventID = event
	p.Reason = reason
	return p
}

// A batch denied as a whole stores the reason on every denied item, and the
// batch card aggregates it once.
func TestDenyReasonStoredOnEveryItemAndAggregated(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch := createOwnerTestBatch(t, book, `{"body":"one"}`, `{"body":"two"}`)

	if _, err := book.Decide(ctx, denyProof(batch.ID, "", "evt-all", "stop everything"), false); err != nil {
		t.Fatal(err)
	}
	stored, found, err := book.Batch(ctx, batch.ID)
	if err != nil || !found {
		t.Fatalf("batch: found=%v err=%v", found, err)
	}
	for i, item := range stored.Items {
		if item.State != ActionDenied || item.DenyReason != "stop everything" {
			t.Fatalf("item %d = %+v", i, item)
		}
	}
	if got := stored.denyReasons(); got != "stop everything" {
		t.Fatalf("batch reasons = %q", got)
	}
}

// Denying items one by one with different reasons keeps each on its item and
// lists both, attributed by position, on the batch card.
func TestDenyReasonsPerItemAndDistinctAggregation(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch := createOwnerTestBatch(t, book, `{"body":"one"}`, `{"body":"two"}`)

	if _, err := book.Decide(ctx, denyProof(batch.ID, batch.Items[0].ID, "evt-1", "first reason"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := book.Decide(ctx, denyProof(batch.ID, batch.Items[1].ID, "evt-2", "second reason"), false); err != nil {
		t.Fatal(err)
	}
	stored, _, err := book.Batch(ctx, batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored.Items[0].DenyReason; got != "first reason" {
		t.Fatalf("item 0 reason = %q", got)
	}
	if got := stored.Items[1].DenyReason; got != "second reason" {
		t.Fatalf("item 1 reason = %q", got)
	}
	got := stored.denyReasons()
	if got != "#1: first reason\n#2: second reason" {
		t.Fatalf("aggregated reasons = %q, want both attributed", got)
	}
}

// One allowed and one denied: the allowed item keeps its grant and canonical
// arguments, and the Agent instructions mention only the denied reason.
func TestMixedAllowAndDenyInstructions(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch := createOwnerTestBatch(t, book, `{"body":"allowed"}`, `{"body":"denied"}`)

	if _, err := book.Decide(ctx, denyProof(batch.ID, batch.Items[0].ID, "evt-allow", ""), true); err != nil {
		t.Fatal(err)
	}
	if _, err := book.Decide(ctx, denyProof(batch.ID, batch.Items[1].ID, "evt-deny", "not needed"), false); err != nil {
		t.Fatal(err)
	}
	stored, _, err := book.Batch(ctx, batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	instr := ApprovedInstructions(stored)
	if !strings.Contains(instr, batch.Items[0].Canonical) || strings.Contains(instr, batch.Items[1].Canonical) {
		t.Fatalf("allowed arguments changed or denied item listed:\n%s", instr)
	}
	if !strings.Contains(instr, "#2: not needed") {
		t.Fatalf("denied reason missing from instructions:\n%s", instr)
	}

	// Projection gives the denied item's own card its reason and the batch card
	// the aggregate, while the allowed card carries no Message.
	var projected []proto.Resolution
	var ids []string
	if err := ProjectDecisions(stored, func(ix proto.Interaction, r proto.Resolution) error {
		ids = append(ids, ix.ID)
		projected = append(projected, r)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var sawDeniedItem, sawBatch bool
	for i, id := range ids {
		switch {
		case id == ActionInteractionID(batch.ID, batch.Items[1].ID):
			sawDeniedItem = true
			if projected[i].Message != "not needed" {
				t.Fatalf("item card Message = %q", projected[i].Message)
			}
		case id == ActionInteractionID(batch.ID, ""):
			sawBatch = true
			if !strings.Contains(projected[i].Message, "not needed") {
				t.Fatalf("batch card Message = %q", projected[i].Message)
			}
		case id == ActionInteractionID(batch.ID, batch.Items[0].ID):
			if projected[i].Message != "" {
				t.Fatalf("allowed card Message = %q, want empty", projected[i].Message)
			}
		}
	}
	if !sawDeniedItem || !sawBatch {
		t.Fatalf("projection missed item/batch cards: %v", ids)
	}
}

// Two events racing for the same item: only the first terminal decision writes
// the state and reason; the later event changes neither.
func TestConcurrentEventsKeepWinningReason(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch := createOwnerTestBatch(t, book, `{"body":"one"}`)
	item := batch.Items[0]

	if _, err := book.Decide(ctx, denyProof(batch.ID, item.ID, "evt-winner", "winner reason"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := book.Decide(ctx, denyProof(batch.ID, item.ID, "evt-loser", "loser reason"), false); err != nil {
		t.Fatal(err)
	}
	stored, _, err := book.Batch(ctx, batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored.Items[0].DenyReason; got != "winner reason" {
		t.Fatalf("stored reason = %q, want winner reason", got)
	}
	if got := stored.denyReasons(); got != "winner reason" {
		t.Fatalf("aggregate = %q", got)
	}

	// The idempotent redelivery of the winning event keeps its reason.
	if _, err := book.Decide(ctx, denyProof(batch.ID, item.ID, "evt-winner", "different text"), false); err != nil {
		t.Fatal(err)
	}
	stored, _, _ = book.Batch(ctx, batch.ID)
	if got := stored.Items[0].DenyReason; got != "winner reason" {
		t.Fatalf("replay changed reason to %q", got)
	}
}

// Reopening the store (restart) and projecting again keeps the stored reason.
func TestDenyReasonSurvivesRestartAndReprojection(t *testing.T) {
	ctx := context.Background()
	st := newDenyReasonStore(t)
	book, ok := NewActionBook(st)
	if !ok {
		t.Fatal("book unavailable")
	}
	batch := createBatchWithStore(t, st, book, `{"body":"one"}`)
	if _, err := book.Decide(ctx, denyProof(batch.ID, batch.Items[0].ID, "evt-1", "after restart"), false); err != nil {
		t.Fatal(err)
	}

	reopened, ok := NewActionBook(st)
	if !ok {
		t.Fatal("reopened book unavailable")
	}
	stored, found, err := reopened.Batch(ctx, batch.ID)
	if err != nil || !found {
		t.Fatalf("reload: found=%v err=%v", found, err)
	}
	if got := stored.Items[0].DenyReason; got != "after restart" {
		t.Fatalf("reason after restart = %q", got)
	}
	var message string
	if err := ProjectDecisions(stored, func(_ proto.Interaction, r proto.Resolution) error {
		if r.Message != "" {
			message = r.Message
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if message != "after restart" {
		t.Fatalf("projected message after restart = %q", message)
	}
}

// An old record without deny_reason decodes with an empty reason and can still
// be decided; a denial decided now stores its reason.
func TestLegacyRecordWithoutDenyReason(t *testing.T) {
	ctx := context.Background()
	st := newDenyReasonStore(t)
	book, ok := NewActionBook(st)
	if !ok {
		t.Fatal("book unavailable")
	}
	batch := createBatchWithStore(t, st, book, `{"body":"one"}`)

	// Rewrite the document with the field removed, as an older program wrote it.
	doc, err := book.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range doc.Batches {
		for j := range doc.Batches[i].Items {
			doc.Batches[i].Items[j].DenyReason = ""
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, ActionBookKey, legacy); err != nil {
		t.Fatal(err)
	}

	reopened, _ := NewActionBook(st)
	if _, err := reopened.Decide(ctx, denyProof(batch.ID, batch.Items[0].ID, "evt-1", "legacy upgrade"), false); err != nil {
		t.Fatal(err)
	}
	stored, _, err := reopened.Batch(ctx, batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored.Items[0].DenyReason; got != "legacy upgrade" {
		t.Fatalf("reason = %q, want the new decision's reason", got)
	}
}

// Code-mode batches keep their existing plan status and instruction shape.
func TestCodePlanDenyReasonDoesNotChangeInstructions(t *testing.T) {
	ctx := context.Background()
	book, _ := newOwnerActionTestBook(t)
	batch, err := book.CreatePlan(ctx, "machine-1", "session-1", []ActionDraft{
		{Tool: "task_update", Input: json.RawMessage(`{"id":"t1"}`)},
	}, true, "codehash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Decide(ctx, denyProof(batch.ID, "", "evt-all", "code no"), false); err != nil {
		t.Fatal(err)
	}
	stored, _, err := book.Batch(ctx, batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored.denyReasons(); got != "code no" {
		t.Fatalf("stored batch reason = %q", got)
	}
	// Approved instructions are unchanged for a denied code-plan batch: it has
	// no granted items, so the existing no-items text is what the plan path uses.
	if got := ApprovedInstructions(stored); !strings.Contains(got, "no remaining approved items") {
		t.Fatalf("instructions = %q", got)
	}
}

// Any decision order: the Agent-facing reason equals the stored winner reasons
// aggregated by item order.
func TestRapidReasonsFollowStoredRecords(t *testing.T) {
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		book, _ := newOwnerActionTestBook(t)
		n := rapid.IntRange(1, 4).Draw(rt, "items")
		inputs := make([]string, n)
		for i := range n {
			inputs[i] = fmt.Sprintf(`{"body":"%d"}`, i)
		}
		batch := createOwnerTestBatch(t, book, inputs...)

		reasons := make(map[string]string)
		event := 0
		for _, item := range batch.Items {
			choice := rapid.IntRange(0, 2).Draw(rt, "choice")
			if choice == 0 {
				continue // pending
			}
			allow := choice == 1
			event++
			reason := ""
			if !allow {
				reason = rapid.SampledFrom([]string{"", "a", "b", "same"}).Draw(rt, "reason")
			}
			p := denyProof(batch.ID, item.ID, fmt.Sprintf("evt-%d", event), reason)
			if _, err := book.Decide(ctx, p, allow); err != nil {
				rt.Fatal(err)
			}
			if !allow {
				reasons[item.ID] = reason
			}
		}

		stored, found, err := book.Batch(ctx, batch.ID)
		if err != nil || !found {
			rt.Fatalf("batch err=%v found=%v", err, found)
		}
		// Read the text back: every item is named with exactly its own reason,
		// and an item without one is not named.
		named := map[int]string{}
		if text := stored.denyReasons(); text != "" && !strings.HasPrefix(text, "#") {
			for i := range stored.Items {
				named[i] = text
			}
		} else if text != "" {
			for line := range strings.SplitSeq(text, "\n") {
				positions, reason, _ := strings.Cut(line, ": ")
				for position := range strings.SplitSeq(positions, ", ") {
					var i int
					if _, err := fmt.Sscanf(position, "#%d", &i); err != nil || named[i-1] != "" {
						rt.Fatalf("position %q in %q: %v", position, text, err)
					}
					named[i-1] = reason
				}
			}
		}
		for i, item := range stored.Items {
			if want := reasons[item.ID]; item.DenyReason != want || named[i] != want {
				rt.Fatalf("item %d: stored %q, named %q, want %q", i, item.DenyReason, named[i], want)
			}
		}
	})
}
