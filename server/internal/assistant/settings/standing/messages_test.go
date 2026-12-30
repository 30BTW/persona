// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"testing"
	"time"
)

func messageTestGrant(scenario string) StandingAuthorization {
	return StandingAuthorization{ID: "sa_messages", Actions: []string{"send"}, Conditions: []string{}, Quote: "Send updates in the example group.",
		Source: "settings", GrantedAt: time.Now().UTC(), Reversible: true,
		Messages: &MessageAuthorization{Channel: "larkcli", Target: "oc_example_group", Scenario: scenario, Identity: "bot"}}
}

func TestOutboundScopeIsStructuredAndConservative(t *testing.T) {
	grant := messageTestGrant("inbox_reply")
	if err := checkStandingGrant(grant); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*StandingAuthorization){
		func(g *StandingAuthorization) { g.Messages.Channel = "other" },
		func(g *StandingAuthorization) { g.Messages.Target = "oc_example_*" },
		func(g *StandingAuthorization) { g.Messages.Target = "oc_example_group:thread:other" },
		func(g *StandingAuthorization) { g.Messages.Scenario = "anything" },
		func(g *StandingAuthorization) { g.Messages.Identity = "auto" },
		func(g *StandingAuthorization) { g.Actions = []string{"send", "delete"} },
		func(g *StandingAuthorization) { g.Conditions = []string{"safe messages only"} },
		func(g *StandingAuthorization) { g.MachineID = "computer" },
		func(g *StandingAuthorization) { g.Directory = "/code/example" },
		func(g *StandingAuthorization) { g.Reversible = false },
	} {
		g := messageTestGrant("inbox_reply")
		mutate(&g)
		if checkStandingGrant(g) == nil {
			t.Fatalf("unsafe grant accepted: %+v / %+v", g, g.Messages)
		}
	}
}
