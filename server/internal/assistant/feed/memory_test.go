package feed

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func memoryCard(id, conversation, ref string, at time.Time, body any) assistantwire.FeedItem {
	raw, _ := json.Marshal(body)
	return assistantwire.FeedItem{ID: id, Conversation: conversation, At: at, Kind: feedMessage, Ref: ref, Body: raw}
}

func TestMemoryDraftCASAndSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	m := &Memory{}
	oldBody := map[string]string{"draft": "old"}
	newBody := map[string]string{"draft": "newer"}
	if fresh, proceed := m.Append(memoryCard("d1", "conv1", "msg1", now, oldBody), false); !fresh || !proceed {
		t.Fatalf("append old: fresh=%v proceed=%v", fresh, proceed)
	}
	// Same timestamp, larger ID: a newer draft on the same message fences undo
	// of the older card.
	if fresh, proceed := m.Append(memoryCard("d2", "conv1", "msg1", now, newBody), false); !fresh || !proceed {
		t.Fatalf("append newer: fresh=%v proceed=%v", fresh, proceed)
	}
	before, ok := m.Find("d1")
	if !ok {
		t.Fatal("old draft missing")
	}
	if m.DecideDraft(before, json.RawMessage(`{"draft":"undo"}`), true) {
		t.Fatal("undo crossed newer draft")
	}

	// Dismissing the newest card succeeds once; the old body then no longer
	// matches the stored body, so its CAS is rejected.
	newest, ok := m.Find("d2")
	if !ok {
		t.Fatal("new draft missing")
	}
	replacement := json.RawMessage(`{"draft":"decided"}`)
	if !m.DecideDraft(newest, replacement, false) {
		t.Fatal("decide newest draft did not apply")
	}
	old := newest
	if m.DecideDraft(old, json.RawMessage(`{"draft":"again"}`), false) {
		t.Fatal("CAS accepted the pre-decision body after replacement")
	}

	// The stored body is a copy: mutating the caller's slice and returned
	// values never reaches the table.
	replacement[0] = '['
	again, ok := m.Find("d2")
	if !ok {
		t.Fatal("decided draft missing")
	}
	var got map[string]string
	if err := json.Unmarshal(again.Body, &got); err != nil || got["draft"] != "decided" {
		t.Fatalf("stored body = %s, want the decision copy", again.Body)
	}
	again.Body[0] = '['
	onceMore, _ := m.Find("d2")
	if string(onceMore.Body) != `{"draft":"decided"}` {
		t.Fatalf("Find returned a mutable body: %s", onceMore.Body)
	}
}

func TestMemoryDeliveryCopiesAndDeduplicates(t *testing.T) {
	now := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	m := &Memory{}

	// A dismissed card with the same inbox message fences the incoming card,
	// and the fence wins over the same-ID once check.
	dismissed := assistantwire.MessageCard{
		TodoID: "todo1", MessageVersion: "mv1", ProgressVersion: "pv1", DismissalID: "dec_1",
	}
	dismissedRaw, _ := json.Marshal(dismissed)
	m.Append(assistantwire.FeedItem{
		ID: "m1", Conversation: "conv1", At: now, Kind: feedMessage, Ref: "inbox-1", Body: dismissedRaw,
	}, false)
	incoming := assistantwire.MessageCard{
		TodoID: "todo1", MessageVersion: "mv1", ProgressVersion: "pv1",
	}
	incomingRaw, _ := json.Marshal(incoming)
	fresh, proceed := m.Append(assistantwire.FeedItem{
		ID: "m1", Conversation: "conv1", At: now.Add(time.Second), Kind: feedMessage, Ref: "inbox-1", Body: incomingRaw,
	}, true)
	if !fresh || proceed {
		t.Fatalf("dismissed draft: fresh=%v proceed=%v, want true,false", fresh, proceed)
	}
	if _, ok := m.Find("m1"); !ok {
		t.Fatal("original dismissed card disappeared")
	}

	// once dedupes a non-dismissed card by ID.
	plain := memoryCard("m2", "conv1", "inbox-2", now, map[string]string{"draft": "hi"})
	if fresh, proceed := m.Append(plain, true); !fresh || !proceed {
		t.Fatalf("first once append: fresh=%v proceed=%v", fresh, proceed)
	}
	if fresh, proceed := m.Append(plain, true); fresh || proceed {
		t.Fatalf("duplicate once append: fresh=%v proceed=%v, want false,false", fresh, proceed)
	}

	// MarkSent changes only cards at or before the timestamp and only once;
	// the returned items are detached copies.
	card := memoryCard("m3", "conv1", "inbox-3", now, map[string]string{"draft": "reply"})
	m.Append(card, false)
	at := now.Add(time.Minute)
	patch, _ := json.Marshal(struct {
		SentAt time.Time `json:"sent_at"`
		Sent   string    `json:"sent,omitempty"`
	}{SentAt: at, Sent: "ok"})
	changed := m.MarkSent("inbox-3", at, patch)
	if len(changed) != 1 || changed[0].ID != "m3" {
		t.Fatalf("MarkSent changed %v, want m3", changed)
	}
	if again := m.MarkSent("inbox-3", at, patch); len(again) != 0 {
		t.Fatalf("reentrant MarkSent changed %d cards, want none", len(again))
	}
	later := memoryCard("m4", "conv1", "inbox-3", now.Add(2*time.Minute), map[string]string{"draft": "later"})
	m.Append(later, false)
	if got := m.MarkSent("inbox-3", at, patch); len(got) != 0 {
		t.Fatalf("MarkSent touched a card after at: %v", got)
	}

	// Read and write copies cannot pollute the table.
	changed[0].Body[0] = '['
	stored, ok := m.Find("m3")
	if !ok || !json.Valid(stored.Body) {
		t.Fatalf("stored sent card corrupted by returned copy: %s", stored.Body)
	}
	stored.Body[0] = '['
	refreshed, _ := m.Find("m3")
	if !json.Valid(refreshed.Body) {
		t.Fatalf("Find copy polluted the table: %s", refreshed.Body)
	}
	input := memoryCard("m5", "conv1", "inbox-5", now, map[string]string{"draft": "input"})
	m.Append(input, false)
	input.Body[0] = '['
	if got, _ := m.Find("m5"); !json.Valid(got.Body) {
		t.Fatalf("Append retained the caller's Body slice: %s", got.Body)
	}
}
