package store

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

func backfillRowFor(ev entry.Evidence, eid string, verdict EvidenceVerdict) EvidenceBackfillRow {
	expect := attributionOf(ev)
	return EvidenceBackfillRow{
		EntryID: eid, QuoteRef: ev.QuoteRef, Source: ev.Source, Ref: ev.Ref, Day: ev.Day, N: ev.N,
		Verdict: verdict, Reason: "synthetic_test", Expect: &expect,
	}
}

func TestEvidenceBackfillApplyIdempotentAndOwnerUntouched(t *testing.T) {
	owner := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-20", N: 1, QuoteRef: "qr-owner",
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
		SessionClass: entry.SessionDirectHuman,
	}
	unverified := owner
	unverified.N, unverified.QuoteRef = 2, "qr-unverified"
	meta := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/host-a/ses-synthetic", Day: "2026-12-20", N: 3, QuoteRef: "qr-meta",
		Speaker: norm.Me, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionMetaDev,
	}
	nonOwner := owner
	nonOwner.N, nonOwner.QuoteRef = 4, "qr-non-owner"
	st := &State{Entries: map[string]*entry.Entry{
		"e-1": {ID: "e-1", Evidence: []entry.Evidence{owner, unverified, meta, nonOwner}},
	}}
	rows := []EvidenceBackfillRow{
		backfillRowFor(owner, "e-1", EvidenceOwner),
		backfillRowFor(unverified, "e-1", EvidenceUnverified),
		backfillRowFor(meta, "e-1", EvidenceUnverified),
		backfillRowFor(nonOwner, "e-1", EvidenceNonOwner),
	}
	plan, err := PlanEvidenceBackfill(st, rows)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.AllExpected || plan.AllTarget || len(plan.Changes) != 3 || plan.S1Evidence != 3 || plan.S1Covered != 3 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	s := &Store{S: st}
	if n, err := ApplyEvidenceBackfill(s, plan); err != nil || n != 3 {
		t.Fatalf("apply n=%d err=%v", n, err)
	}
	got := st.Entries["e-1"].Evidence
	if attributionOf(got[0]) != attributionOf(owner) {
		t.Fatalf("owner row changed: %+v", got[0])
	}
	for _, i := range []int{1, 2} {
		if got[i].Speaker != norm.UnverifiedSpeaker || got[i].Who != "" || got[i].Role != "" ||
			got[i].Authority != "" || got[i].SessionClass != "" {
			t.Fatalf("unverified row %d not cleared: %+v", i, got[i])
		}
	}
	if got[3].Role != "other" || got[3].Authority != entry.AuthAutomatedDispatch || got[3].Who != "" ||
		got[3].SessionClass != "" {
		t.Fatalf("non-owner row not rewritten: %+v", got[3])
	}

	// Same input and same expected old values: whole batch is already at target, so rerun is a no-op.
	plan2, err := PlanEvidenceBackfill(st, rows)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.AllExpected || !plan2.AllTarget || len(plan2.Changes) != 0 {
		t.Fatalf("rerun not idempotent: %+v", plan2)
	}
	if n, err := ApplyEvidenceBackfill(s, plan2); err != nil || n != 0 {
		t.Fatalf("rerun apply n=%d err=%v", n, err)
	}
}

func TestEvidenceBackfillRejectsDriftAndMixedBatch(t *testing.T) {
	ev := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-20", N: 1, QuoteRef: "qr-1",
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
	}
	t.Run("field drift", func(t *testing.T) {
		drifted := ev
		st := &State{Entries: map[string]*entry.Entry{"e-1": {ID: "e-1", Evidence: []entry.Evidence{drifted}}}}
		row := backfillRowFor(ev, "e-1", EvidenceUnverified)
		drifted.Who = "person:other"
		st.Entries["e-1"].Evidence[0] = drifted
		if _, err := PlanEvidenceBackfill(st, []EvidenceBackfillRow{row}); err == nil || !strings.Contains(err.Error(), "mixed old/target") {
			t.Fatalf("expected drift rejection, got %v", err)
		}
	})

	t.Run("mixed applied and old rows", func(t *testing.T) {
		ev2 := ev
		ev2.N, ev2.QuoteRef = 2, "qr-2"
		st := &State{Entries: map[string]*entry.Entry{"e-1": {ID: "e-1", Evidence: []entry.Evidence{ev, ev2}}}}
		rows := []EvidenceBackfillRow{
			backfillRowFor(ev, "e-1", EvidenceUnverified),
			backfillRowFor(ev2, "e-1", EvidenceUnverified),
		}
		if _, err := PlanEvidenceBackfill(st, rows); err != nil {
			t.Fatal(err)
		}
		// Move only the first row to target, then require the whole batch to be either old or target.
		st.Entries["e-1"].Evidence[0].Speaker = norm.UnverifiedSpeaker
		st.Entries["e-1"].Evidence[0].Who, st.Entries["e-1"].Evidence[0].Role = "", ""
		st.Entries["e-1"].Evidence[0].Authority, st.Entries["e-1"].Evidence[0].SessionClass = "", ""
		if _, err := PlanEvidenceBackfill(st, rows); err == nil || !strings.Contains(err.Error(), "mixed old/target") {
			t.Fatalf("expected mixed-batch rejection, got %v", err)
		}
	})
}

func TestEvidenceBackfillMissingRowAndInputValidation(t *testing.T) {
	ev := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-20", N: 1, QuoteRef: "qr-1",
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
	}
	st := &State{Entries: map[string]*entry.Entry{"e-1": {ID: "e-1", Evidence: []entry.Evidence{ev}}}}
	row := backfillRowFor(ev, "e-1", EvidenceOwner)
	row.QuoteRef = "qr-missing"
	if _, err := PlanEvidenceBackfill(st, []EvidenceBackfillRow{row}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing row must reject, got %v", err)
	}

	ev2 := ev
	ev2.N, ev2.QuoteRef = 2, "qr-2"
	st.Entries["e-1"].Evidence = []entry.Evidence{ev, ev2}
	if _, err := PlanEvidenceBackfill(st, []EvidenceBackfillRow{backfillRowFor(ev, "e-1", EvidenceOwner)}); err != nil {
		t.Fatalf("unselected S1 rows must remain untouched and need no input row: %v", err)
	}

	raw := []byte(`{"entry_id":"e-1","verdict":"owner"}` + "\n")
	if _, _, err := ParseEvidenceBackfillInput(raw); err == nil {
		t.Fatal("malformed input accepted")
	}
	unknown := []byte(`{"entry_id":"e-1","qr":"q","source":"S1","ref":"r","day":"2026-12-20","verdict":"owner","reason":"x","expect":{},"extra":1}` + "\n")
	if _, _, err := ParseEvidenceBackfillInput(unknown); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown field accepted: %v", err)
	}
}
