// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"testing"
	"time"
)

func standingRegistryGrant() StandingAuthorization {
	return StandingAuthorization{MachineID: "box", Directory: "/code/example", Actions: []string{"merge"}, Conditions: []string{"ci_green", "no_conflicts"}, Quote: "Merge the example project when checks pass and there are no conflicts.", Source: "main conversation, user message", Reversible: true}
}

func TestStandingAuthorizationRejectsBroadOrMutatedGrants(t *testing.T) {
	for _, dir := range []string{"/", "/code/*", "/code/example/"} {
		grant := standingRegistryGrant()
		grant.Directory = dir
		if _, err := prepareStandingChange(StandingAuthorizations{}, StandingAuthorizations{Authorizations: []StandingAuthorization{grant}}, time.Now()); err == nil {
			t.Errorf("broad/ambiguous: %q", dir)
		}
	}
	grant := standingRegistryGrant()
	grant.ID, grant.GrantedAt = "sa_existing", time.Now()
	before := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{grant}}
	grant.Actions = []string{"merge", "deploy-production"}
	if _, err := prepareStandingChange(before, StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{grant}}, time.Now()); err == nil {
		t.Fatal("existing grant silently expanded")
	}
}
