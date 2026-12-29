package ledger

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestDirectRuleProvenanceCountsOnlyVerifiedOwnerEvidence(t *testing.T) {
	verified := entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfCorrection,
		SessionClass: entry.SessionDirectHuman, Quote: "synthetic verified requirement",
	}
	evs := []entry.Evidence{verified}
	for _, day := range []string{"2026-01-05", "2026-02-09", "2026-03-16"} {
		evs = append(evs,
			entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: day,
				Speaker: norm.UnverifiedSpeaker, Quote: "synthetic unresolved"},
			entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: day,
				Speaker: "Persona", Role: "other", Authority: entry.AuthAutomatedDispatch, Quote: "synthetic relay"},
			entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/enkeep.ses_synthetic", Day: day,
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
				Quote: "synthetic legacy unknown"})
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-1": {ID: "e-1", Grain: entry.Action, Evidence: evs},
		"e-2": {ID: "e-2", Grain: entry.Action, Evidence: []entry.Evidence{verified}},
	}}
	r := &LedgerRule{ID: "lr-synthetic", EvidenceIDs: []string{"e-1", "e-2"}}
	prov := directRuleProvenanceWith(r, st, nil)
	if prov.quotes != 1 || len(prov.weeks) != 1 || len(prov.scenes) != 1 {
		t.Fatalf("direct provenance = quotes %d weeks %v scenes %v, want one of each", prov.quotes, prov.weeks, prov.scenes)
	}
}

func TestAutoHardStandingRecomputesOwnerQuoteFromEvidence(t *testing.T) {
	legacy := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/host-a/enkeep.ses_synthetic", Day: "2026-12-10",
		Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfStatement,
		Quote: "synthetic legacy requirement",
	}
	e := &entry.Entry{ID: "e-1", Grain: entry.Action, Type: "correction", Evidence: []entry.Evidence{legacy}}
	st := &store.State{Entries: map[string]*entry.Entry{"e-1": e}}
	r := autoHardFixture("lr-synthetic")
	r.EvidenceIDs = []string{"e-1"}
	s := NewState()
	pol := DefaultPolicy()
	if ok, reason := s.standingQualifiedWithReason(r, st, "2026-12-11", pol, false); ok || reason != entry.ExitReasonAutoHardNoUserQuote {
		t.Fatalf("unverified legacy evidence qualified: ok=%t reason=%q", ok, reason)
	}
	e.Evidence[0] = entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/persona-synthetic", Day: "2026-12-10",
		Who: entry.WhoSelf, Role: "user", Speaker: norm.Me, Authority: entry.AuthDirectSelfCorrection,
		SessionClass: entry.SessionDirectHuman, Quote: "synthetic verified requirement",
	}
	if ok, reason := s.standingQualifiedWithReason(r, st, "2026-12-11", pol, false); !ok {
		t.Fatalf("verified owner evidence rejected: reason=%q", reason)
	}
}
