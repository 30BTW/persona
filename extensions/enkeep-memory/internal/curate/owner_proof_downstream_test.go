package curate

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

const syntheticCorrectionQuote = "Stop applying greenhouse watering schedule changes directly, verify and confirm first instead."

// syntheticAgentOwnerEvidence returns the pre-backfill shape of a direct owner
// statement in an agent session. The unverified result is exactly the
// attribution written by evidence-backfill: speaker unverified and all four
// owner-attribution fields cleared.
func syntheticAgentOwnerEvidence(verified bool) entry.Evidence {
	ev := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/synthetic-host/synthetic-session",
		Day:          "2026-12-15",
		N:            1,
		Who:          entry.WhoSelf,
		Role:         voice.RoleUser,
		Authority:    entry.AuthDirectSelfCorrection,
		SessionClass: entry.SessionDirectHuman,
		Workspace:    "project-alpha",
		Quote:        syntheticCorrectionQuote,
	}
	if !verified {
		ev.Speaker = norm.UnverifiedSpeaker
		ev.Who = ""
		ev.Role = ""
		ev.Authority = ""
		ev.SessionClass = ""
	}
	return ev
}

func syntheticClaimEntry(ev entry.Evidence) *entry.Entry {
	return &entry.Entry{
		ID:       "e-synthetic-owner-downstream",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Type:     "rule",
		Status:   entry.Candidate,
		Evidence: []entry.Evidence{ev},
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Leverage: &entry.Leverage{Reach: entry.ReachProject},
	}
}

func observeSyntheticClaimGroup(t *testing.T, e *entry.Entry) entry.ClaimGroup {
	t.Helper()
	obs, rejected := buildClaimObservationsForEvidence(e, e.Evidence)
	if rejected || len(obs) != 1 {
		t.Fatalf("observations=%d rejected=%v, want one", len(obs), rejected)
	}
	c := entry.NewClaims()
	if _, err := c.Observe(obs[0]); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(c.G) != 1 || !c.GroupsWellFormed() {
		t.Fatalf("claims not well formed: %+v", c.G)
	}
	return c.G[0]
}

func TestUnverifiedAgentEvidenceDoesNotDriveFastAutoOverwrite(t *testing.T) {
	for _, verified := range []bool{false, true} {
		ev := syntheticAgentOwnerEvidence(verified)
		got, _ := qualifyingFastCorrectionRowWithQuote(&store.State{}, &store.State{}, []entry.Evidence{ev})
		if verified && got == nil {
			t.Fatalf("control: verified owner correction was rejected: %+v", ev)
		}
		if !verified && got != nil {
			t.Fatalf("unverified agent evidence qualified for fast auto-overwrite: %+v", *got)
		}
	}
}

func TestUnverifiedAgentEvidenceDoesNotEnableConflictSupersession(t *testing.T) {
	run := func(t *testing.T, verified bool) *ledger.LedgerRule {
		t.Helper()
		ev := syntheticAgentOwnerEvidence(verified)
		st := &store.State{Entries: map[string]*entry.Entry{
			"e-synthetic-newer": {ID: "e-synthetic-newer", Evidence: []entry.Evidence{ev}},
		}}
		s := ledger.NewState()
		older := &ledger.LedgerRule{
			ID: "lr-synthetic-older", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
			Text:   "Proceed directly with routine greenhouse watering schedule changes",
			Status: ledger.StatusActive, Origin: ledger.OriginExtracted,
			FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-08",
		}
		newer := &ledger.LedgerRule{
			ID: "lr-synthetic-newer", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
			Text:   "Verify and confirm routine greenhouse watering schedule changes before applying",
			Status: ledger.StatusActive, Origin: ledger.OriginExtracted,
			EvidenceIDs: []string{"e-synthetic-newer"},
			FirstSeen:   "2026-12-09", LastEvidenceAt: "2026-12-15",
		}
		s.Rules[older.ID] = older
		s.Rules[newer.ID] = newer
		s.ResolveConflicts(st, "2026-12-20")
		return newer
	}

	unverified := run(t, false)
	if unverified.SupersedesRuleID != "" || len(unverified.SupersedesRuleIDs) != 0 {
		t.Fatalf("unverified agent evidence auto-superseded older rule: single=%q ids=%v",
			unverified.SupersedesRuleID, unverified.SupersedesRuleIDs)
	}
	verified := run(t, true)
	if verified.SupersedesRuleID != "lr-synthetic-older" {
		t.Fatalf("control: verified correction did not supersede: single=%q ids=%v",
			verified.SupersedesRuleID, verified.SupersedesRuleIDs)
	}
}

func TestUnverifiedAgentEvidenceDoesNotPassSchemeAPromotion(t *testing.T) {
	for _, verified := range []bool{false, true} {
		ev := syntheticAgentOwnerEvidence(verified)
		e := &entry.Entry{
			ID: "e-synthetic-scheme-a", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Status: entry.Stable, Origin: entry.Behavior, MemoryClassV06: entry.ClassUniversalContract,
			Evidence: []entry.Evidence{ev},
		}
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		r := &ledger.LedgerRule{
			ID: "lr-synthetic-scheme-a", Kind: ledger.KindRule, Scope: "global",
			Text:   "Always rinse watering cans before storing dried herbs",
			Status: ledger.StatusProposed, Origin: ledger.OriginExtracted,
			PermissionPolarity: ledger.PermissionRestrictOrVerify,
			EvidenceIDs:        []string{e.ID},
			FirstSeen:          "2026-12-15", LastEvidenceAt: "2026-12-15",
		}
		s := ledger.NewState()
		s.Rules[r.ID] = r
		ok, basis, why := s.MeetsSchemeA(r, st, "2026-12-20")
		if ok {
			t.Fatalf("verified=%v: Scheme A passed with basis=%+v", verified, basis)
		}
		if !verified && why != "no_non_s6_user_quote" {
			t.Fatalf("unverified evidence reached a later Scheme A gate: why=%q basis=%+v", why, basis)
		}
		if verified && why == "no_non_s6_user_quote" {
			t.Fatalf("control: verified owner quote was not counted: why=%q", why)
		}
	}
}

func TestUnverifiedAgentEvidenceDoesNotPromoteGuardrailDirectly(t *testing.T) {
	const today = "2026-12-15"
	for _, verified := range []bool{false, true} {
		ev := syntheticAgentOwnerEvidence(verified)
		e := &entry.Entry{
			ID: "e-synthetic-guard", Facet: entry.Interaction, Grain: entry.Action,
			Type: entry.LedgerKindGuardrail, Status: entry.Candidate, Last: today,
			Evidence: []entry.Evidence{ev},
		}
		st := &store.State{
			Entries:    map[string]*entry.Entry{e.ID: e},
			ActiveDays: []string{today},
		}
		direct := hasDirectSelfEvidence(st, e)
		dec, _ := Settle(st, e, Tally{}, today)
		if verified {
			if !direct || dec.Status != entry.Stable {
				t.Fatalf("control: verified guardrail direct=%v decision=%+v", direct, dec)
			}
			continue
		}
		if direct {
			t.Fatal("unverified agent evidence counted as direct self evidence")
		}
		if dec.Status == entry.Stable {
			t.Fatalf("unverified agent evidence promoted candidate to stable: %+v", dec)
		}
	}
}

func TestUnverifiedAgentClaimCoordinateHasNoRecallOwnerScope(t *testing.T) {
	ev := syntheticAgentOwnerEvidence(false)
	e := syntheticClaimEntry(ev)
	g := observeSyntheticClaimGroup(t, e)
	if len(g.P) != 1 || !strings.EqualFold(strings.TrimSpace(g.P[0].RK), "agents") || g.P[0].Ow != -1 {
		t.Fatalf("fixture coordinates=%+v, want one RK=agents Ow=-1", g.P)
	}

	// Simulate a persisted pre-backfill direct flag: read-side gating must not
	// trust K.D when every agent coordinate is unresolved.
	g.K.D = true
	if g.K.T == nil {
		g.K.T = &entry.ClaimTime{}
	}
	g.K.T.Lt = true
	in := settle.ClaimGroupInput(g, settle.ClaimsContext{
		ID: e.ID, KnownProjects: []string{"project-alpha"}, PersonFact: true,
	})
	if len(in.Evidence) != 0 || len(in.Scopes) != 0 || in.Reach != "" ||
		in.PersonFact || in.TimeUnlimitedStated {
		t.Fatalf("unverified coordinate supplied recall owner inputs: %+v", in)
	}
	app := settle.ComputeApplicability(in)
	if app.Place.Value != settle.TriUnstated || len(app.Place.LimitedTo) != 0 {
		t.Fatalf("unverified coordinate changed recall place: %+v", app.Place)
	}
}

// TestLedgerMergeRulesDoesNotAdoptUnverifiedOwnerWeeksOrActivate exercises the
// effective ledger merge path used by accepted merge proposals. HydratedDays
// counts activity days for every evidence row; HydratedWeeks and
// RuleProvenance.UserWeeks are the owner-quote day/week set consumed by recall
// and promotion. The verified control proves the same fixture reaches Scheme A
// and becomes Active when the dropped party really supplies a third owner week.
func TestLedgerMergeRulesDoesNotAdoptUnverifiedOwnerWeeksOrActivate(t *testing.T) {
	const asOf = "2026-12-20"
	for _, verifiedDrop := range []bool{false, true} {
		name := "unverified_drop"
		if verifiedDrop {
			name = "verified_control"
		}
		t.Run(name, func(t *testing.T) {
			agent := syntheticAgentOwnerEvidence(true)
			agent.Day = "2026-12-01"
			card := syntheticAgentOwnerEvidence(true)
			card.Source = entry.SrcAsk
			card.Ref = "asks/synthetic-card"
			card.Day = "2026-12-08"
			dropEv := syntheticAgentOwnerEvidence(verifiedDrop)
			dropEv.Day = "2026-12-15"

			entries := map[string]*entry.Entry{
				"e-synthetic-keep-agent": {
					ID: "e-synthetic-keep-agent", Facet: entry.Interaction, Grain: entry.Action,
					Type: "rule", Status: entry.Stable, Origin: entry.Behavior,
					MemoryClassV06: entry.ClassUniversalContract, Evidence: []entry.Evidence{agent},
				},
				"e-synthetic-keep-card": {
					ID: "e-synthetic-keep-card", Facet: entry.Interaction, Grain: entry.Action,
					Type: "rule", Status: entry.Stable, Origin: entry.Behavior,
					MemoryClassV06: entry.ClassUniversalContract, Evidence: []entry.Evidence{card},
				},
				"e-synthetic-drop": {
					ID: "e-synthetic-drop", Facet: entry.Interaction, Grain: entry.Action,
					Type: "rule", Status: entry.Stable, Origin: entry.Behavior,
					MemoryClassV06: entry.ClassUniversalContract, Evidence: []entry.Evidence{dropEv},
				},
			}
			st := &store.State{Entries: entries}
			s := ledger.NewState()
			keep := &ledger.LedgerRule{
				ID: "lr-synthetic-keep", Kind: ledger.KindRule, Scope: "global",
				Text:   "Always rinse watering cans before storing dried herbs",
				Status: ledger.StatusProposed, Origin: ledger.OriginExtracted,
				PermissionPolarity: ledger.PermissionRestrictOrVerify,
				EvidenceIDs:        []string{"e-synthetic-keep-agent", "e-synthetic-keep-card"},
				FirstSeen:          "2026-12-01", LastEvidenceAt: "2026-12-08",
			}
			drop := &ledger.LedgerRule{
				ID: "lr-synthetic-drop", Kind: ledger.KindRule, Scope: "global",
				Text:   "Rinse watering cans before storing dried herbs",
				Status: ledger.StatusProposed, Origin: ledger.OriginExtracted,
				PermissionPolarity: ledger.PermissionRestrictOrVerify,
				EvidenceIDs:        []string{"e-synthetic-drop"},
				FirstSeen:          "2026-12-15", LastEvidenceAt: "2026-12-15",
			}
			s.Rules[keep.ID] = keep
			s.Rules[drop.ID] = drop
			if !ledger.HydrateRule(keep, st) || !ledger.HydrateRule(drop, st) {
				t.Fatalf("fixture hydration did not change both rules: keep=%v drop=%v",
					keep.HydratedWeeks, drop.HydratedWeeks)
			}
			beforeWeeks := slices.Clone(keep.HydratedWeeks)
			beforeProv := ledger.CollectRuleProvenance(keep, st)
			if len(beforeProv.UserWeeks) != 2 {
				t.Fatalf("keep fixture owner weeks=%v, want 2", beforeProv.UserWeeks)
			}

			if err := s.MergeRules(keep.ID, []string{drop.ID}, "", "", "", nil, asOf); err != nil {
				t.Fatalf("MergeRules: %v", err)
			}
			afterProv := ledger.CollectRuleProvenance(keep, st)
			if !verifiedDrop {
				if !slices.Equal(beforeWeeks, keep.HydratedWeeks) {
					t.Fatalf("unverified merge increased HydratedWeeks: before=%v after=%v",
						beforeWeeks, keep.HydratedWeeks)
				}
				if !slices.Equal(beforeProv.UserWeeks, afterProv.UserWeeks) {
					t.Fatalf("unverified merge increased owner weeks: before=%v after=%v",
						beforeProv.UserWeeks, afterProv.UserWeeks)
				}
			} else if len(afterProv.UserWeeks) != 3 {
				t.Fatalf("verified control owner weeks=%v, want 3", afterProv.UserWeeks)
			}

			ok, basis, why := s.MeetsSchemeA(keep, st, asOf)
			pol := ledger.Policy{StandingAutoPromoteMode: ledger.StandingAutoPromoteActive}
			_, promoted, _ := s.EvaluateAutoPromotionsBounded(st, asOf, pol, 5, 2)
			if !verifiedDrop {
				if ok || why == "no_non_s6_user_quote" {
					t.Fatalf("unverified merge passed Scheme A: ok=%v why=%q basis=%+v", ok, why, basis)
				}
				if why != "iso_weeks_2_below_3" {
					t.Fatalf("Scheme A reason=%q, want iso_weeks_2_below_3 (basis=%+v)", why, basis)
				}
				if promoted != 0 || keep.Status != ledger.StatusProposed {
					t.Fatalf("unverified merge activated rule: promoted=%d status=%q", promoted, keep.Status)
				}
				return
			}
			if !ok || keep.Status != ledger.StatusActive || promoted == 0 {
				t.Fatalf("verified control did not activate: ok=%v why=%q basis=%+v promoted=%d status=%q",
					ok, why, basis, promoted, keep.Status)
			}
		})
	}
}
