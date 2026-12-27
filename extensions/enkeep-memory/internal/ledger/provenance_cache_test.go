package ledger

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestLedgerEnsureProvenanceCacheClearsPollutedAndIsIdempotent(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
		},
		Entries: map[string]*entry.Entry{
			"e-rule": {
				ID:     "e-rule",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Status: entry.Stable,
				Evidence: []entry.Evidence{
					{
						Source:    entry.SrcAgent,
						Ref:       "agents/host-a/ses-auto",
						Day:       "2026-12-02", // 2026-W49 (polluted)
						Who:       entry.WhoSelf,
						Role:      "user",
						Authority: entry.AuthDirectSelfStatement,
						Quote:     "Automated task prompt",
					},
					{
						Source:       entry.SrcAssistant,
						Ref:          "chats/c1",
						Day:          "2026-12-09", // 2026-W50 (genuine)
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Always keep schema migrations idempotent",
					},
				},
			},
		},
	}

	ls := NewState()
	ls.Rules["lr-1"] = &LedgerRule{
		ID:                 "lr-1",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Text:               "Always keep schema migrations idempotent",
		EvidenceIDs:        []string{"e-rule"},
		HydratedWeeks:      []string{"2026-W49", "2026-W50"},
		HydratedSceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
		PromotionBasis: &PromotionBasis{
			ISOWeeks:   2,
			SceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
			Method:     "2w2s_relaxed",
		},
	}

	rep1 := EnsureProvenanceCache(ls, st)
	if rep1.Skipped || rep1.RulesUpdated != 1 || rep1.PromotionBasesUpdated != 1 {
		t.Fatalf("first EnsureProvenanceCache = %+v", rep1)
	}
	if ls.Version != StateVersion {
		t.Fatalf("ledger.State.Version changed to %d, want %d", ls.Version, StateVersion)
	}
	if ls.ProvenanceCacheVersion != CurrentProvenanceCacheVersion {
		t.Fatalf("ProvenanceCacheVersion = %d, want %d", ls.ProvenanceCacheVersion, CurrentProvenanceCacheVersion)
	}
	r := ls.Rules["lr-1"]
	if !slices.Equal(r.HydratedWeeks, []string{"2026-W50"}) {
		t.Fatalf("HydratedWeeks = %v, want [2026-W50]", r.HydratedWeeks)
	}
	if !slices.Equal(r.HydratedSceneTypes, []string{entry.SceneAssistantChat}) {
		t.Fatalf("HydratedSceneTypes = %v, want [%s]", r.HydratedSceneTypes, entry.SceneAssistantChat)
	}
	if r.PromotionBasis == nil || r.PromotionBasis.ISOWeeks != 1 || !slices.Equal(r.PromotionBasis.SceneTypes, []string{entry.SceneAssistantChat}) {
		t.Fatalf("PromotionBasis not recomputed cleanly: %+v", r.PromotionBasis)
	}

	// Second call must be a strict zero-work no-op.
	rep2 := EnsureProvenanceCache(ls, st)
	if !rep2.Skipped || rep2.RulesUpdated != 0 {
		t.Fatalf("second EnsureProvenanceCache was not a no-op: %+v", rep2)
	}
}

// M1: selective ledger recompute leaves untouched rules intact, follows MergedInto on retired
// class roots instead of wiping, preserves unresolvable rules, and reports missing rules on rollback.
func TestSelectiveLedgerRecomputeMergedIntoAndPreservationM1(t *testing.T) {
	st := &store.State{
		Version: store.Version,
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-changed": {ByPersona: true, SessionClass: entry.SessionDispatchedTask, SessionClassReason: "by_persona"},
		},
		Entries: map[string]*entry.Entry{
			"leaf-ok": {
				ID: "leaf-ok", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Stable,
				ObservedUserWeeks: []string{"2026-W50"}, ObservedSceneTypes: []string{entry.SceneAssistantChat},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAgent, Ref: "agents/host-a/ses-changed", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Quote: "Auto line"},
					{Source: entry.SrcAssistant, Ref: "chats/c1", Day: "2026-12-09", Who: entry.WhoSelf, Role: "user", Quote: "Keep releases reversible"},
				},
			},
			"cls-old": {
				ID: "cls-old", Facet: entry.Judgement, Grain: entry.Class, Status: entry.Retired, MergedInto: "cls-live",
			},
			"cls-live": {
				ID: "cls-live", Facet: entry.Judgement, Grain: entry.Class, Status: entry.Stable, Members: []string{"leaf-ok"},
			},
		},
	}
	ls := NewState()
	ls.Rules["r-merged"] = &LedgerRule{
		ID: "r-merged", Kind: KindGuardrail, Status: StatusActive, Text: "Keep releases reversible",
		EvidenceIDs: []string{"cls-old"}, HydratedWeeks: []string{"2026-W49", "2026-W50"}, HydratedSceneTypes: []string{entry.SceneHumanSession, entry.SceneAssistantChat},
		PromotionBasis: &PromotionBasis{ISOWeeks: 2, SceneTypes: []string{entry.SceneHumanSession, entry.SceneAssistantChat}, Method: "evidence_auto"},
	}
	ls.Rules["r-untouched"] = &LedgerRule{
		ID: "r-untouched", Kind: KindRule, Status: StatusHard, Text: "Untouched rule",
		HydratedWeeks: []string{"2026-W30", "2026-W31"}, HydratedSceneTypes: []string{entry.SceneAssistantChat},
	}
	ls.Rules["r-unresolvable"] = &LedgerRule{
		ID: "r-unresolvable", Kind: KindRule, Status: StatusActive, Text: "Missing cold root rule",
		EvidenceIDs: []string{"leaf-ok", "cold-missing-root"}, HydratedWeeks: []string{"2026-W40", "2026-W49"}, HydratedSceneTypes: []string{entry.SceneAssistantChat},
	}

	changed := map[string]bool{"host-a/ses-changed": true}
	affected := store.AffectedEntriesForSessions(st, changed)
	rep, changes := RecomputeProvenanceCacheForSessions(ls, st, changed, affected)
	if !slices.Equal(ls.Rules["r-untouched"].HydratedWeeks, []string{"2026-W30", "2026-W31"}) {
		t.Fatalf("M1: untouched rule was modified: %+v", ls.Rules["r-untouched"])
	}
	if !slices.Equal(ls.Rules["r-merged"].HydratedWeeks, []string{"2026-W50"}) {
		t.Fatalf("M1: merged class root was wiped instead of following MergedInto: %v", ls.Rules["r-merged"].HydratedWeeks)
	}
	if !slices.Equal(ls.Rules["r-unresolvable"].HydratedWeeks, []string{"2026-W40", "2026-W49"}) || !slices.Contains(rep.PreservedUnresolvableIDs, "r-unresolvable") {
		t.Fatalf("M1: unresolvable rule not preserved: weeks=%v preserved=%v", ls.Rules["r-unresolvable"].HydratedWeeks, rep.PreservedUnresolvableIDs)
	}
	if len(changes) != 1 || changes[0].ID != "r-merged" {
		t.Fatalf("expected 1 rule change for r-merged, got %+v", changes)
	}

	// Missing rule on rollback must be counted and listed (not silently skipped).
	delete(ls.Rules, "r-merged")
	_, _, _, miss, _, missIDs := ApplyProvenanceCacheJournal(ls, store.SessionBackfillJournal{RuleChanges: changes}, true, false)
	if miss != 1 || !slices.Equal(missIDs, []string{"r-merged"}) {
		t.Fatalf("missing rule rollback = (%d, %v), want (1, [r-merged])", miss, missIDs)
	}

	// R2-N2: @-suffixed ev.Ref matches changedSessions; retired MergedInto targeting cold/missing
	// entry preserves original rule provenance instead of zeroing.
	st.Entries["leaf-at"] = &entry.Entry{
		ID: "leaf-at", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Stable,
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/host-a/ses-changed@m1", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
	st.Entries["cls-cold-merge"] = &entry.Entry{
		ID: "cls-cold-merge", Facet: entry.Judgement, Grain: entry.Class, Status: entry.Retired, MergedInto: "cold-target-not-in-hot",
	}
	ls2 := NewState()
	ls2.Rules["r-at"] = &LedgerRule{
		ID: "r-at", Kind: KindRule, Status: StatusActive, Text: "At suffix rule",
		EvidenceIDs: []string{"leaf-at"}, HydratedWeeks: []string{"2026-W49"}, HydratedSceneTypes: []string{entry.SceneHumanSession},
	}
	ls2.Rules["r-cold-merge"] = &LedgerRule{
		ID: "r-cold-merge", Kind: KindRule, Status: StatusActive, Text: "Cold merge target rule",
		EvidenceIDs: []string{"leaf-at", "cls-cold-merge"}, HydratedWeeks: []string{"2026-W40"}, HydratedSceneTypes: []string{entry.SceneAssistantChat},
	}
	rep2, _ := RecomputeProvenanceCacheForSessions(ls2, st, changed, map[string]bool{})
	if len(ls2.Rules["r-at"].HydratedWeeks) != 0 {
		t.Fatalf("R2-N2: @-suffixed ev.Ref did not trigger rule recompute: %v", ls2.Rules["r-at"].HydratedWeeks)
	}
	if !slices.Equal(ls2.Rules["r-cold-merge"].HydratedWeeks, []string{"2026-W40"}) || !slices.Contains(rep2.PreservedUnresolvableIDs, "r-cold-merge") {
		t.Fatalf("R2-N2: cold MergedInto target was zeroed instead of preserved: weeks=%v preserved=%v", ls2.Rules["r-cold-merge"].HydratedWeeks, rep2.PreservedUnresolvableIDs)
	}
}
