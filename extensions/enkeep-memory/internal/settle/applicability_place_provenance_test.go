package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func claimFixture(t *testing.T, evs ...entry.Evidence) entry.ClaimGroup {
	t.Helper()
	e := &entry.Entry{
		ID: "u-synthetic", Facet: entry.Persona, Type: "current_work",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Evidence: evs,
	}
	c, err := entry.LegacyClaims(e, "")
	if err != nil {
		t.Fatal(err)
	}
	return c.G[0]
}

func agentEvidence(ws string, verified bool) entry.Evidence {
	ev := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/synthetic-session", Day: "2026-12-01",
		Role: "user", Speaker: "来源待核", Workspace: ws,
	}
	if verified {
		ev.Speaker = ""
		ev.Who = entry.WhoSelf
		ev.Authority = entry.AuthDirectSelfStatement
		ev.SessionClass = entry.SessionDirectHuman
		ev.Quote = "synthetic direct owner statement"
	}
	return ev
}

func TestClaimGroupInputFiltersAgentCoordsByOw(t *testing.T) {
	for _, ws := range []string{"", "project-alpha"} {
		g := claimFixture(t, agentEvidence(ws, false))
		in := ClaimGroupInput(g, ClaimsContext{KnownProjects: []string{"Project-Alpha"}})
		app := ComputeApplicability(in)
		if app.Place.Value != TriUnstated || len(app.Place.LimitedTo) != 0 || len(in.Evidence) != 0 {
			t.Fatalf("ws=%q unverified group: in.evidence=%d place=%+v", ws, len(in.Evidence), app.Place)
		}
	}
	g := claimFixture(t, agentEvidence("project-alpha", true))
	in := ClaimGroupInput(g, ClaimsContext{KnownProjects: []string{"Project-Alpha"}})
	if len(in.Evidence) != 1 {
		t.Fatalf("verified evidence filtered: %d", len(in.Evidence))
	}
}

func TestClaimGroupInputOldZeroAndKDDoNotProveOwner(t *testing.T) {
	g := claimFixture(t, agentEvidence("project-alpha", true))
	g.K.D = true
	for i := range g.P {
		g.P[i].Ow = 0
	}
	if claimGroupDirect(g) {
		t.Fatal("K.D became effective without a verified coordinate")
	}
	app := ComputeApplicability(ClaimGroupInput(g, ClaimsContext{KnownProjects: []string{"Project-Alpha"}}))
	if app.Place.Value != TriUnstated || len(app.Place.LimitedTo) != 0 {
		t.Fatalf("old ow=0 group narrowed place: %+v", app.Place)
	}
}

func TestClaimGroupInputFiltersOnlyAgentPartOfMixedGroup(t *testing.T) {
	s1 := entry.Evidence{Source: "S1", Ref: "chats/synthetic", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user"}
	g := claimFixture(t, s1, agentEvidence("project-alpha", false))
	in := ClaimGroupInput(g, ClaimsContext{KnownProjects: []string{"Project-Alpha"}})
	if len(in.Evidence) != 1 || in.Evidence[0].Source != "S1" {
		t.Fatalf("evidence = %+v, want only S1", in.Evidence)
	}
}
