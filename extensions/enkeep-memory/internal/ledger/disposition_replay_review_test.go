package ledger

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func replayReviewEntry(id, ref, day, last string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Type: "correction", Text: "Synthetic correction " + id,
		Last: last, LedgerRef: "rule-keep",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: ref, Day: day, Who: entry.WhoSelf, Role: "user",
			Speaker: "synthetic", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfCorrection, Quote: "Synthetic direct correction quote",
		}},
	}
}

func TestUndoReplayCrossDayViolationMatchesDirectAccounting(t *testing.T) {
	keep := dispLedgerRule("rule-keep", StatusActive)
	s := dispLedgerState(keep)
	before := s.Clone()
	if !s.ConfirmSupervisorRule(keep.ID, false, "2026-12-29") {
		t.Fatal("supervisor catalog failed")
	}
	op := RetirementOperation{}
	s.FinishDisposition(&op, before, nil)
	e := replayReviewEntry("entry-cross-day", "chats/synth-cross-day", "2026-12-27", "2026-12-27")
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	AccountFromEntryWithPolicy(s, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	want := before.Clone()
	AccountFromEntryWithPolicy(want, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	e.Last = "2026-12-29"
	if _, err := s.UndoDisposition(op.ID, "2026-12-29T12:00:00Z", st); err != nil {
		t.Fatalf("undo cross-day violation: %v", err)
	}
	got, expected := s.Rules[keep.ID], want.Rules[keep.ID]
	if !reflect.DeepEqual(got.EvidenceIDs, expected.EvidenceIDs) ||
		!reflect.DeepEqual(got.ViolationIDs, expected.ViolationIDs) ||
		!reflect.DeepEqual(got.DistinctDays, expected.DistinctDays) ||
		got.EvidenceCount != expected.EvidenceCount {
		t.Fatalf("replay mismatch evidence=%v/%v violations=%v/%v days=%v/%v counts=%d/%d",
			got.EvidenceIDs, expected.EvidenceIDs, got.ViolationIDs, expected.ViolationIDs,
			got.DistinctDays, expected.DistinctDays, got.EvidenceCount, expected.EvidenceCount)
	}
}

func TestUndoReplayReturnsDropBackingEvidenceToDrop(t *testing.T) {
	keep, drop := dispLedgerRule("rule-keep", StatusActive), dispLedgerRule("rule-drop", StatusActive)
	s := dispLedgerState(keep, drop)
	before := s.Clone()
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "", "", "", nil, "2026-12-29",
		MergeOptions{Actor: ConfirmedBySupervisor, NamedHard: true}); err != nil {
		t.Fatal(err)
	}
	op := RetirementOperation{}
	s.FinishDisposition(&op, before, nil)
	e := replayReviewEntry("entry-drop-backing", "chats/synth-drop-backing", "2026-12-29", "2026-12-29")
	e.LedgerRef = drop.ID
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	AccountFromEntryWithPolicy(s, st, e, RelReinforce, "2026-12-29", DefaultPolicy())
	want := before.Clone()
	AccountFromEntryWithPolicy(want, st, e, RelReinforce, "2026-12-29", DefaultPolicy())
	if _, err := s.UndoDisposition(op.ID, "2026-12-29T12:00:00Z", st); err != nil {
		t.Fatalf("undo merge backing evidence: %v", err)
	}
	gotDrop, expectedDrop := s.Rules[drop.ID], want.Rules[drop.ID]
	if !reflect.DeepEqual(gotDrop.EvidenceIDs, expectedDrop.EvidenceIDs) {
		t.Fatalf("drop evidence=%v want %v", gotDrop.EvidenceIDs, expectedDrop.EvidenceIDs)
	}
	newIDs := newSightingIDs(want.Rules[drop.ID].EvidenceIDs, before.Rules[drop.ID].EvidenceIDs)
	for _, id := range newIDs {
		if slicesContainsString(s.Rules[keep.ID].EvidenceIDs, id) {
			t.Fatalf("new drop evidence %s remained on keep", id)
		}
	}
}

func slicesContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestUndoReplayMismatchRejectsWholeBatchWithoutChangingLedger(t *testing.T) {
	r := dispLedgerRule("rule-replay-mismatch", StatusActive)
	s := dispLedgerState(r)
	before := s.Clone()
	if !s.ConfirmSupervisorRule(r.ID, false, "2026-12-29") {
		t.Fatal("supervisor catalog failed")
	}
	op := RetirementOperation{}
	s.FinishDisposition(&op, before, nil)
	e := replayReviewEntry("entry-unreproduced", "chats/synth-replay-mismatch", "2026-12-29", "2026-12-29")
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	// A raw entry ID resolves to the backing entry, but normal accounting emits a
	// sighting ID with its evidence ref and day. The trial must reject that mismatch.
	r.EvidenceIDs = append(r.EvidenceIDs, e.ID)
	beforeAttempt := s.Clone()
	_, err := s.UndoDisposition(op.ID, "2026-12-29T12:00:00Z", st)
	if err == nil || !strings.Contains(err.Error(), "was not reproduced") {
		t.Fatalf("undo mismatch error = %v", err)
	}
	if !reflect.DeepEqual(s, beforeAttempt) {
		t.Fatal("rejected replay changed the live ledger")
	}
	if _, ok := s.DispositionOperation(op.ID); !ok || s.RetirementOps[0].UndoneAt != "" {
		t.Fatal("rejected replay marked the operation undone")
	}
}
