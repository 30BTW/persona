package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// The queue of the owner's words keeps each line once by its place, reads a window in (at, id) order with its
// filters and a cursor, lets a triage sort a line (but never over the owner's correction), and forgets lines past the
// retention (docs/assistant/owner-utterances.md).
func TestOwnerUtterancesQueue(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	line := func(item string, at time.Time, source string) OwnerUtteranceRow {
		return OwnerUtteranceRow{At: at, Channel: UtteranceChannelPersona, MachineID: "hub", SessionID: "main", ItemID: item,
			ConversationTitle: "Main", Text: "Book the dentist for " + item, Source: source,
			Evidence: json.RawMessage(`{"rule":"chat_search_index"}`)}
	}
	put := func(r OwnerUtteranceRow) bool {
		t.Helper()
		stored, err := d.PutOwnerUtterance(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	if !put(line("a", base, UtteranceSourceOwnerApp)) || !put(line("b", base.Add(time.Minute), UtteranceSourceOwnerApp)) ||
		!put(line("c", base.Add(2*time.Minute), UtteranceSourceOwnerTyped)) {
		t.Fatal("a new line was not stored")
	}
	again := line("a", base.Add(time.Hour), UtteranceSourceOwnerApp)
	again.Text = "a different text at the same place"
	if put(again) {
		t.Fatal("a line at a stored place was stored again")
	}

	all := OwnerUtteranceQuery{Since: base, Until: base.Add(time.Hour), Limit: 10}
	got, err := d.OwnerUtterances(ctx, all)
	if err != nil || len(got) != 3 {
		t.Fatalf("the window holds %d lines (%v), want 3", len(got), err)
	}
	if got[0].ItemID != "a" || got[0].Text != "Book the dentist for a" || got[0].TriageState != UtteranceStatePending ||
		!got[0].TriagedAt.IsZero() || got[0].ConversationTitle != "Main" || string(got[0].Evidence) != `{"rule": "chat_search_index"}` {
		t.Fatalf("the first line read back as %+v", got[0])
	}

	// Filters, a cursor and the window's ends.
	typed, err := d.OwnerUtterances(ctx, OwnerUtteranceQuery{Since: base, Until: base.Add(time.Hour), Sources: []string{UtteranceSourceOwnerTyped}, Limit: 10})
	if err != nil || len(typed) != 1 || typed[0].ItemID != "c" {
		t.Fatalf("the typed lines: %+v, %v", typed, err)
	}
	page, err := d.OwnerUtterances(ctx, OwnerUtteranceQuery{Since: base, Until: base.Add(time.Hour), Limit: 1,
		AfterAt: got[0].At, AfterID: got[0].ID})
	if err != nil || len(page) != 1 || page[0].ItemID != "b" {
		t.Fatalf("the page after the first line: %+v, %v", page, err)
	}
	if late, err := d.OwnerUtterances(ctx, OwnerUtteranceQuery{Since: base.Add(2 * time.Minute), Until: base.Add(time.Hour), Limit: 10}); err != nil || len(late) != 1 {
		t.Fatalf("the window from the third line: %+v, %v", late, err)
	}

	// A triage sorts a line, again over an earlier triage; a line the owner corrected keeps the correction.
	sorted := OwnerUtteranceTriage{ID: got[0].ID, State: UtteranceStateSorted, Triage: "task:t1", Reason: "the dentist task",
		Model: "triage-model", PromptVersion: 1, At: base.Add(time.Hour)}
	if err := d.SortOwnerUtterance(ctx, sorted); err != nil {
		t.Fatal(err)
	}
	notOwner := OwnerUtteranceTriage{ID: got[1].ID, State: UtteranceStateNotOwner, Reason: "an Agent's relay",
		Model: "triage-model", PromptVersion: 1, At: base.Add(time.Hour)}
	if err := d.SortOwnerUtterance(ctx, notOwner); err != nil {
		t.Fatal(err)
	}
	pending, err := d.OwnerUtterances(ctx, OwnerUtteranceQuery{Since: base, Until: base.Add(time.Hour), States: []string{UtteranceStatePending}, Limit: 10})
	if err != nil || len(pending) != 1 || pending[0].ItemID != "c" {
		t.Fatalf("pending after two triages: %+v, %v", pending, err)
	}
	if err := d.SortOwnerUtterance(ctx, OwnerUtteranceTriage{ID: got[0].ID + 1000, State: UtteranceStateSorted, Triage: "unsure",
		Reason: "x", Model: "m", PromptVersion: 1, At: base}); !errors.Is(err, ErrUtteranceMissing) {
		t.Fatalf("sorting an unknown line: %v", err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE owner_utterances SET corrected = 'not_task', corrected_at = now() WHERE id = $1`, got[0].ID); err != nil {
		t.Fatal(err)
	}
	sorted.Triage = "unsure"
	if err := d.SortOwnerUtterance(ctx, sorted); !errors.Is(err, ErrUtteranceCorrected) {
		t.Fatalf("a triage over the owner's correction: %v", err)
	}
	first, err := d.OwnerUtterances(ctx, OwnerUtteranceQuery{Since: base, Until: base.Add(time.Second), Limit: 1})
	if err != nil || len(first) != 1 || first[0].Triage != "task:t1" || first[0].Corrected != "not_task" || first[0].CorrectedAt.IsZero() ||
		first[0].TriageReason != "the dentist task" || first[0].TriagePromptVersion != 1 || first[0].TriagedAt.IsZero() {
		t.Fatalf("the corrected line: %+v, %v", first, err)
	}

	// The table refuses what the code never writes: an unknown source, a sorted line without a verdict.
	bad := line("d", base, "agent")
	if _, err := d.PutOwnerUtterance(ctx, bad); err == nil {
		t.Fatal("a line of another sender's source was stored")
	}
	if err := d.SortOwnerUtterance(ctx, OwnerUtteranceTriage{ID: got[2].ID, State: UtteranceStateSorted, Reason: "x", Model: "m",
		PromptVersion: 1, At: base}); err == nil {
		t.Fatal("a sorted line without a verdict was stored")
	}

	other := line("e", base.Add(3*time.Minute), UtteranceSourceOwnerApp)
	other.SessionID = "trip"
	put(other)
	if err := d.DropOwnerUtterances(ctx, "hub", "trip"); err != nil {
		t.Fatal(err)
	}
	if left, err := d.OwnerUtterances(ctx, all); err != nil || len(left) != 3 {
		t.Fatalf("after dropping another conversation: %+v, %v", left, err)
	}

	if err := d.PruneOwnerUtterances(ctx, base.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if left, err := d.OwnerUtterances(ctx, all); err != nil || len(left) != 1 || left[0].ItemID != "c" {
		t.Fatalf("after pruning: %+v, %v", left, err)
	}
}

// The backfill reads one kind of work event in a window, oldest first.
func TestOwnerInputEventsBetween(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i, kind := range []string{"owner_input", "triaged", "owner_input", "owner_input"} {
		if err := d.AddWorkEvent(ctx, WorkEvent{At: base.Add(time.Duration(i) * time.Hour), MachineID: "mbp", SessionID: "s",
			Kind: kind, Detail: map[string]any{"text": "words"}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.OwnerInputEventsBetween(ctx, "owner_input", base, base.Add(3*time.Hour))
	if err != nil || len(got) != 2 || !got[0].At.Equal(base) || !got[1].At.Equal(base.Add(2*time.Hour)) || got[1].Detail["text"] != "words" {
		t.Fatalf("owner_input events in the window: %+v, %v", got, err)
	}
}
