package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestEntryIsCorrectionForCountDirectEvidence(t *testing.T) {
	e := &entry.Entry{
		ID: "i-direct-evidence", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: "Synthetic direct correction", Status: entry.Stable,
		Flags: []string{"fast_hot:2026-12-01"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synthetic", Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
			Quote: "Do not add a hook",
		}},
	}
	st := &State{Entries: map[string]*entry.Entry{e.ID: e}}
	if !st.EntryIsCorrectionForCount(e) {
		t.Fatal("type=rule with direct self-correction evidence must still count")
	}
	e.Evidence[0].Reported = true
	if st.EntryIsCorrectionForCount(e) {
		t.Fatal("reported/forwarded correction evidence must not count as direct self-correction")
	}
}

func TestColdSummarySupervisorRepeatMarkAndUndo(t *testing.T) {
	leaf := &entry.Entry{
		ID: "i-cold-repeat", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: "Synthetic requirement", Status: entry.Stable, Origin: entry.Behavior,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAsk, Ref: "asks/synthetic-cold-repeat", Day: "2026-12-28",
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman, Quote: "Synthetic calm requirement",
		}},
	}
	root := &entry.Entry{ID: "i-cold-repeat-class", Grain: entry.Class, Members: []string{leaf.ID}}
	st := &State{Entries: map[string]*entry.Entry{leaf.ID: leaf, root.ID: root}}
	lookup := func(id string) *entry.Entry { return st.Entries[id] }
	hot := map[string]bool{}
	build := func() (int, bool) {
		ov := buildOverviewMemberSummary(st, hot, root, lookup)
		lg := buildLedgerMemberSummary(st, hot, root, lookup)
		isCorr := len(lg.Leaves) == 1 && lg.Leaves[0].IsCorr
		if ov == nil {
			return 0, isCorr
		}
		return len(ov.CorrRefs), isCorr
	}
	if refs, isCorr := build(); refs != 0 || isCorr {
		t.Fatalf("unmarked cold summary refs=%d isCorr=%v", refs, isCorr)
	}
	leaf.Verdicts = []entry.Verdict{{Disposition: &entry.DispositionRecord{Repeat: true, PendingDay: "2026-12-28"}}}
	if refs, isCorr := build(); refs != 1 || !isCorr {
		t.Fatalf("marked cold summary refs=%d isCorr=%v", refs, isCorr)
	}
	leaf.Verdicts = nil
	if refs, isCorr := build(); refs != 0 || isCorr {
		t.Fatalf("undone cold summary refs=%d isCorr=%v", refs, isCorr)
	}
	leaf.Evidence[0].Authority = entry.AuthDirectSelfCorrection
	leaf.Verdicts = []entry.Verdict{{Disposition: &entry.DispositionRecord{Action: "merge", PendingDay: "2026-12-28"}}}
	if refs, isCorr := build(); refs != 1 || !isCorr {
		t.Fatalf("unmarked direct correction lost cold count: refs=%d isCorr=%v", refs, isCorr)
	}
	leaf.Verdicts[0].Disposition.Action = "discard"
	if refs, isCorr := build(); refs != 0 || isCorr {
		t.Fatalf("discard kept cold count: refs=%d isCorr=%v", refs, isCorr)
	}
}

func TestColdSummariesCountOnlyRealCorrectionsWithFreshMarker(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  string
		want bool
	}{
		{"durable calm requirement", "rule", false},
		{"real correction", "correction", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaf := &entry.Entry{
				ID: "i-leaf", Facet: entry.Interaction, Grain: entry.Action, Type: tc.typ,
				Text: "Synthetic requirement", Status: entry.Stable, Origin: entry.Behavior,
				Flags: []string{"fast_hot:2026-12-01", "durable"},
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/synthetic", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
					Quote: "End the reply after the result",
				}},
			}
			root := &entry.Entry{ID: "i-class", Grain: entry.Class, Members: []string{leaf.ID}}
			st := &State{Entries: map[string]*entry.Entry{leaf.ID: leaf, root.ID: root}}
			lookup := func(id string) *entry.Entry { return st.Entries[id] }
			hot := map[string]bool{}

			ov := buildOverviewMemberSummary(st, hot, root, lookup)
			if got := ov != nil && len(ov.CorrRefs) > 0; got != tc.want {
				t.Fatalf("overview CorrRefs counted = %t (%+v), want %t", got, ov, tc.want)
			}
			lg := buildLedgerMemberSummary(st, hot, root, lookup)
			if lg == nil || len(lg.Leaves) != 1 || lg.Leaves[0].IsCorr != tc.want {
				t.Fatalf("ledger leaves = %+v, want one IsCorr=%t", lg, tc.want)
			}
		})
	}
}
