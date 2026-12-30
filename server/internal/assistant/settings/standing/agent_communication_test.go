// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
)

func TestAgentCommunicationDelegationScopeAndLegacyTarget(t *testing.T) {
	now := time.Now().UTC()
	for _, target := range []string{"", agentCommunicationLegacyTarget} {
		g := StandingAuthorization{ID: "sa_agent", Actions: []string{"send"}, Conditions: []string{}, Quote: "owner scope", Source: "owner", GrantedAt: now, Reversible: true,
			Messages: &MessageAuthorization{Channel: "larkcli", Target: target, Scenario: "assistant_message", Identity: "bot", Delegation: &agentCommunicationScope{
				MachineID: "server", SessionID: "s1", Recipients: []string{"oc_exact"}, Topic: "example", ExpiresAt: now.Add(time.Hour),
			}}}
		stored := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}}
		if err := checkStandingGrant(g); err != nil {
			t.Fatalf("target=%q: %v", target, err)
		}
		if CoversMessage(stored, MessageAuthorization{Channel: "larkcli", Target: "oc_other", Scenario: "assistant_message", Identity: "bot"}) {
			t.Fatalf("target=%q: narrow delegation covered a general rule", target)
		}
	}
	g := StandingAuthorization{ID: "sa_agent", Actions: []string{"send"}, Conditions: []string{}, Quote: "owner scope", Source: "owner", GrantedAt: now, Reversible: true,
		Messages: &MessageAuthorization{Channel: "larkcli", Scenario: "assistant_message", Identity: "user", Delegation: &agentCommunicationScope{
			MachineID: "server", SessionID: "s1", Recipients: []string{"oc_exact"}, Topic: "example", ExpiresAt: now.Add(time.Hour),
		}}}
	before := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}}
	after, err := prepareStandingChange(before, before, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Authorizations) != 1 || after.Authorizations[0].ID != g.ID || after.Authorizations[0].Messages.Target != agentCommunicationLegacyTarget {
		t.Fatalf("unexpected normalized grant: %+v", after.Authorizations)
	}
	// The old reader's validation is exactly validMessageChat: neither the reserved value nor an empty target may be
	// interpreted as a valid exact chat. Empty was its explicit all-chats wildcard, hence the reserved non-oc_ value.
	if outboundvoice.ValidMessageChat(agentCommunicationLegacyTarget) {
		t.Fatal("legacy reader would accept the delegation target as an exact chat")
	}
	bad := before
	bad.Authorizations = []StandingAuthorization{g}
	bad.Authorizations[0].ID = ""
	bad.Authorizations[0].GrantedAt = time.Time{}
	bad.Authorizations[0].Messages.Target = "oc_other_recipient"
	if _, err := prepareStandingChange(before, bad, now); err == nil {
		t.Fatal("an arbitrary delegation target was silently normalized")
	}
}
