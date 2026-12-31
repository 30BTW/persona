package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestExpiredPendingMarkerDoesNotTurnFreshOrdinaryQuoteIntoCorrectionBonus(t *testing.T) {
	e := &entry.Entry{
		ID: "calm-expired", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: "End after the result", Status: entry.Candidate, Origin: entry.Behavior,
		Flags: []string{"fast_hot:2026-12-01", "durable"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/calm", Day: "2026-12-29",
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
			Quote: "End after the result",
		}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	if bonus, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true); ok || bonus != 0 {
		t.Fatalf("expired marker plus ordinary quote earned correction bonus: bonus=%d ok=%t", bonus, ok)
	}
}

func TestLedgerRecallRequiresFreshRowAndDiscardSuppressesBothRecalls(t *testing.T) {
	direct := func(day, authority string) entry.Evidence {
		return entry.Evidence{Source: entry.SrcChat, Ref: "chats/recall-" + day, Day: day,
			Who: entry.WhoSelf, Role: "user", Authority: entry.SpeakerAuthority(authority), Quote: "Synthetic requirement"}
	}
	t.Run("stale direct evidence plus recent calm restatement", func(t *testing.T) {
		e := &entry.Entry{ID: "ledger-stale-direct", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Status: entry.Candidate, Origin: entry.Behavior, Flags: []string{"fast_hot:2026-12-29"},
			Evidence: []entry.Evidence{direct("2026-12-20", string(entry.AuthDirectSelfCorrection)), direct("2026-12-29", string(entry.AuthDirectSelfStatement))}}
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		r := entry.ResidentLedgerItem{ID: "rule-stale", Text: "Synthetic rule", CoveredIDs: []string{e.ID}}
		if bonus, ok := recentLedgerCorrectionRecallBonus(st, r, "2026-12-30", true); ok || bonus != 0 {
			t.Fatalf("stale direct row earned ledger recall: bonus=%d ok=%t", bonus, ok)
		}
	})
	t.Run("marked verified row versus unverified same-day row", func(t *testing.T) {
		e := &entry.Entry{ID: "ledger-repeat-row", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Status: entry.Candidate, Origin: entry.Behavior, Last: "2026-12-29",
			Verdicts: []entry.Verdict{{Disposition: &entry.DispositionRecord{Repeat: true, PendingDay: "2026-12-29"}}}}
		unverified := direct("2026-12-29", string(entry.AuthDirectSelfStatement))
		unverified.Ch = entry.ChannelASR
		e.Evidence = []entry.Evidence{unverified}
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		r := entry.ResidentLedgerItem{ID: "rule-repeat-row", Text: "Synthetic rule", CoveredIDs: []string{e.ID}}
		if st.SupervisorMarkedEvidence(e, unverified) {
			t.Fatal("ASR row unexpectedly passed verified owner evidence")
		}
		if bonus, ok := recentLedgerCorrectionRecallBonus(st, r, "2026-12-30", true); ok || bonus != 0 {
			t.Fatalf("unverified row earned ledger recall: bonus=%d ok=%t", bonus, ok)
		}
		verified := direct("2026-12-29", string(entry.AuthDirectSelfStatement))
		e.Evidence = append(e.Evidence, verified)
		if bonus, ok := recentLedgerCorrectionRecallBonus(st, r, "2026-12-30", true); !ok || bonus == 0 {
			t.Fatalf("verified marked row lost ledger recall: bonus=%d ok=%t", bonus, ok)
		}
	})
	t.Run("discard and next occurrence", func(t *testing.T) {
		e := &entry.Entry{ID: "correction-discard-recall", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
			Status: entry.Candidate, Origin: entry.Behavior, Last: "2026-12-29", Evidence: []entry.Evidence{direct("2026-12-29", "")},
			Verdicts: []entry.Verdict{{Disposition: &entry.DispositionRecord{Action: "discard", PendingDay: "2026-12-29"}}}}
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		r := entry.ResidentLedgerItem{ID: "rule-discard", Text: "Synthetic rule", CoveredIDs: []string{e.ID}}
		if b, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true); ok || b != 0 {
			t.Fatalf("discarded entry recall=%d ok=%t", b, ok)
		}
		if b, ok := recentLedgerCorrectionRecallBonus(st, r, "2026-12-30", true); ok || b != 0 {
			t.Fatalf("discarded ledger recall=%d ok=%t", b, ok)
		}
		e.Flags = []string{"fast_hot:2026-12-30"}
		if b, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true); !ok || b == 0 {
			t.Fatalf("reoccurred entry recall=%d ok=%t", b, ok)
		}
		if b, ok := recentLedgerCorrectionRecallBonus(st, r, "2026-12-30", true); !ok || b == 0 {
			t.Fatalf("reoccurred ledger recall=%d ok=%t", b, ok)
		}
	})
}

func TestSupervisorRepeatRecordRestoresFreshRecallBonusAfterDisposition(t *testing.T) {
	e := &entry.Entry{
		ID: "repeat-decided", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: "End after the result", Status: entry.Candidate, Origin: entry.Behavior,
		Last: "2026-12-29",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/repeat-decided", Day: "2026-12-29",
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
			Quote: "End after the result",
		}},
		Verdicts: []entry.Verdict{{Disposition: &entry.DispositionRecord{Repeat: true, PendingDay: "2026-12-29"}}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	if bonus, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true); !ok || bonus == 0 {
		t.Fatalf("marked decided entry recall bonus=%d ok=%t", bonus, ok)
	}
	r := entry.ResidentLedgerItem{ID: "rule-repeat", Text: "End after the result", CoveredIDs: []string{e.ID}}
	if bonus, ok := recentLedgerCorrectionRecallBonus(st, r, "2026-12-30", true); !ok || bonus == 0 {
		t.Fatalf("marked ledger recall bonus=%d ok=%t", bonus, ok)
	}
	e.Verdicts[0].Disposition.Repeat = false
	if _, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true); ok {
		t.Fatal("unmarked decided entry unexpectedly earned correction recall")
	}
	e.Evidence[0].Authority = entry.AuthDirectSelfCorrection
	if bonus, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true); !ok || bonus == 0 {
		t.Fatalf("previously recognized direct correction lost recall after disposition: bonus=%d ok=%t", bonus, ok)
	}
	e.Verdicts[0].Disposition.Action = "discard"
	if _, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true); ok {
		t.Fatal("discarded direct correction earned recall")
	}
}

func TestFreshDurableCalmRequirementGetsNoCorrectionBonusButRealOneDoes(t *testing.T) {
	mk := func(id, typ string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: typ,
			Text: "Synthetic " + id, Status: entry.Candidate, Origin: entry.Behavior,
			Flags: []string{"fast_hot:2026-12-29", "durable"},
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat, Ref: "chats/" + id, Day: "2026-12-29",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
				Quote: "End after the result",
			}},
		}
	}
	for _, tc := range []struct {
		id, typ string
		want    bool
	}{{"calm-fresh", "rule", false}, {"real-fresh", "correction", true}} {
		e := mk(tc.id, tc.typ)
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		bonus, ok := recentExplicitCorrectionRecallResolved(st, e, "2026-12-30", true)
		if got := ok && bonus > 0; got != tc.want {
			t.Fatalf("%s: bonus=%d ok=%t, want counted=%t", tc.id, bonus, ok, tc.want)
		}
	}
}
