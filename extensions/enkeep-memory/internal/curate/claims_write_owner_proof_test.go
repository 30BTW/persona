package curate

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestClaimObservationsCarryPerRowOwnerProof(t *testing.T) {
	owner := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/synthetic/session", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman, Workspace: "project-alpha",
	}
	unverified := owner
	unverified.Who = ""
	unverified.Authority = ""
	unverified.SessionClass = ""
	unverified.Speaker = norm.UnverifiedSpeaker
	unverified.Workspace = "project-beta"

	e := &entry.Entry{
		ID: "u-synthetic", Facet: entry.Persona, Type: "current_work",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Evidence: []entry.Evidence{owner, unverified},
	}
	obs, rejected := buildClaimObservationsForEvidence(e, e.Evidence)
	if rejected || len(obs) != 1 {
		t.Fatalf("obs=%d rejected=%v", len(obs), rejected)
	}
	if len(obs[0].Rows) != 2 || obs[0].Rows[0].Ow != entry.ClaimOwnerVerified || obs[0].Rows[1].Ow != -1 {
		t.Fatalf("rows=%+v, want verified and unverified conclusions", obs[0].Rows)
	}
	c := entry.NewClaims()
	if _, err := c.Observe(obs[0]); err != nil {
		t.Fatal(err)
	}
	if len(c.G) != 1 || len(c.G[0].P) != 2 || !c.GroupsWellFormed() {
		t.Fatalf("claims=%+v, want two well-formed coordinates", c)
	}
}

func TestClaimObservationOrderDoesNotChangeOwnerCoordinates(t *testing.T) {
	mk := func(verified bool, n int) entry.Evidence {
		ev := entry.Evidence{
			Source: entry.SrcAgent, Ref: "agents/synthetic/session", Day: "2026-12-01", N: n,
			Role: "user", Speaker: norm.UnverifiedSpeaker, Workspace: "project-alpha",
		}
		if verified {
			ev.Speaker = ""
			ev.Who = entry.WhoSelf
			ev.Authority = entry.AuthDirectSelfStatement
			ev.SessionClass = entry.SessionDirectHuman
		}
		return ev
	}
	a, b := mk(true, 1), mk(false, 2)
	type result struct {
		group entry.ClaimGroup
		app   settle.Applicability
	}
	var results []result
	for _, evs := range [][]entry.Evidence{{a, b}, {b, a}} {
		e := &entry.Entry{
			ID: "u-order", Evidence: evs,
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
			Leverage: &entry.Leverage{Reach: entry.ReachProject},
		}
		obs, rejected := buildClaimObservationsForEvidence(e, evs)
		if rejected || len(obs) != 1 {
			t.Fatalf("obs=%d rejected=%v, want one observation", len(obs), rejected)
		}
		c := entry.NewClaims()
		if _, err := c.Observe(obs[0]); err != nil {
			t.Fatal(err)
		}
		if !c.GroupsWellFormed() || len(c.G) != 1 {
			t.Fatalf("malformed claims: %+v", c.G)
		}
		owners := map[int8]int{}
		for _, p := range c.G[0].P {
			owners[p.Ow]++
		}
		if owners[entry.ClaimOwnerVerified] != 1 || owners[-1] != 1 {
			t.Fatalf("coordinate owner proofs = %v, want one verified and one unresolved: %+v", owners, c.G[0].P)
		}
		in := settle.ClaimGroupInput(c.G[0], settle.ClaimsContext{
			ID: e.ID, KnownProjects: []string{"project-alpha"},
		})
		results = append(results, result{group: c.G[0], app: settle.ComputeApplicability(in)})
	}
	if !reflect.DeepEqual(results[0].group, results[1].group) {
		t.Fatalf("evidence order changed final claims:\nfirst=%+v\nsecond=%+v", results[0].group, results[1].group)
	}
	if !reflect.DeepEqual(results[0].app, results[1].app) {
		t.Fatalf("evidence order changed applicability:\nfirst=%+v\nsecond=%+v", results[0].app, results[1].app)
	}
	if results[0].app.Place.Value != settle.TriLimited || len(results[0].app.Place.LimitedTo) == 0 {
		t.Fatalf("order-equivalence fixture did not exercise a project bound: %+v", results[0].app.Place)
	}
}
