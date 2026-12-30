package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestNucleus4KWireGateCoversFoldAndUnavailableFallback(t *testing.T) {
	const asOf = "2026-12-12"
	foldReading := &settle.ClaimsReading{
		ID: "lr-wire-fold",
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnstated, ExcludeAll: true},
			},
		}},
	}
	fallbackCorrections := []settle.ClaimsCorrection{{
		Event: settle.ApplicabilityCorrection{
			ID: "ac-wire-fallback", At: "2026-12-11T00:00:00Z",
			Type: settle.ApplicabilityNotHere, Dimension: settle.CorrectionDimensionPlace,
			Place:      &settle.Place{System: settle.SystemPersona, Project: "other-proj"},
			DirectUser: true,
		},
	}}
	fallbackReading := &settle.ClaimsReading{
		ID: "lr-wire-fallback",
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
			},
		}},
	}
	hard := func(id string, reading *settle.ClaimsReading, corrections []settle.ClaimsCorrection) Candidate {
		return Candidate{
			ID: id, Text: "[硬] Verify the seasonal checklist before the review.",
			Bucket: BucketContract, L1: true, FromLedger: true, Hard: true,
			LedgerStatus: entry.LedgerStatusHard, Origin: "user_authored",
			ConfirmedBy: "user", HardReason: "user_confirmed", UserOwned: true,
			Facet: string(entry.Workflow), Domain: WireDomainGeneral, Score: 100,
			ApplicabilityReading: reading, ApplicabilityCorrections: corrections,
		}
	}
	cands := []Candidate{
		hard("lr-wire-fold", foldReading, nil),
		hard("lr-wire-fallback", fallbackReading, fallbackCorrections),
		hard("lr-wire-good", nil, nil),
	}
	src := &exitline.ClaimsSource{Mode: exitline.ClaimsReadOn, CorrectionsLoaded: true}
	audit := &WireApplicabilityAudit{}
	opts := ResidentOptions{
		StandingProfile:         StandingProfileNucleus4K,
		AsOfDay:                 asOf,
		ClaimsSource:            src,
		WireApplicabilityActive: true,
		WireFoldOptions:         &WireFoldOptions{Now: asOf},
		wirePreExcludeAudit:     audit,
	}
	chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KTotalBudgetBytes, 100, opts)
	got := map[string]bool{}
	for _, c := range chosen {
		got[c.ID] = true
	}
	if !got["lr-wire-good"] || got["lr-wire-fold"] || got["lr-wire-fallback"] {
		t.Fatalf("wire gate standing IDs = %v, want only lr-wire-good", got)
	}
	reasons := map[string]string{}
	for _, tr := range traces {
		reasons[tr.ID] = tr.ExcludeReason
	}
	for _, id := range []string{"lr-wire-fold", "lr-wire-fallback"} {
		if reasons[id] != entry.ExitReasonApplicabilityNoSend {
			t.Fatalf("%s exit reason = %q, want %q (all traces=%+v)", id, reasons[id], entry.ExitReasonApplicabilityNoSend, traces)
		}
	}
}

func TestNucleus4KWireGateBlocksDisjointRuleExecutors(t *testing.T) {
	reading := &settle.ClaimsReading{
		ID: "lr-actor-disjoint",
		Groups: []settle.ClaimGroupReading{{
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnstated},
				Actor: settle.ActorApplicability{Value: settle.TriLimited, LimitedTo: []settle.ActorRole{settle.ActorWorker}},
			},
		}},
	}
	c := Candidate{
		ID: "lr-actor-disjoint", Text: "[硬] Verify the seasonal checklist before the review.",
		Bucket: BucketContract, FromLedger: true, Hard: true, LedgerStatus: entry.LedgerStatusHard,
		ConfirmedBy: "user", HardReason: "user_confirmed", Facet: string(entry.Workflow),
		Domain: WireDomainGeneral, ApplicabilityReading: reading, ruleExecutors: []string{"main", "leader"},
	}
	src := &exitline.ClaimsSource{Mode: exitline.ClaimsReadOn, CorrectionsLoaded: true}
	opts := ResidentOptions{
		StandingProfile: StandingProfileNucleus4K, AsOfDay: "2026-12-12", ClaimsSource: src,
		WireApplicabilityActive: true, WireFoldOptions: &WireFoldOptions{Now: "2026-12-12"},
	}
	chosen, traces := ResidentWithinWithOptions([]Candidate{c}, Nucleus4KTotalBudgetBytes, 100, opts)
	if len(chosen) != 0 {
		t.Fatalf("disjoint actor rule entered standing: %+v", chosen)
	}
	found := false
	for _, tr := range traces {
		if tr.ID != c.ID {
			continue
		}
		found = true
		if tr.ExcludeReason != entry.ExitReasonApplicabilityNoSend {
			t.Fatalf("trace reason = %q, want applicability_no_send", tr.ExcludeReason)
		}
	}
	if !found {
		t.Fatalf("missing blocked trace: %+v", traces)
	}
}

func TestNucleus4KExcludedL0UsesRecallReason(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	e := &entry.Entry{
		ID: "e-nucleus-l0", Facet: entry.Interaction, Status: entry.Stable,
		Origin: entry.SelfReport, Text: "Keep the complete audit context for seasonal review.",
	}
	tr := classifyExcludedL0Trace(st, e, newStandingCoverageIndex(0), CompileOptions{
		StandingProfile: StandingProfileNucleus4K,
	})
	if tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonNucleus4KNonNucleusRecallOnly {
		t.Fatalf("L0 exit trace = %+v, want %s/%s", tr, entry.ExitDispRecallOnly, entry.ExitReasonNucleus4KNonNucleusRecallOnly)
	}
}
