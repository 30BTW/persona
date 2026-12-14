package upgrade

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPublishedHubPolicy(t *testing.T) {
	declaration, err := PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ParseHubPolicy(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkBridgePolicy(policy, db.CurrentCompatibility); err != nil {
		t.Fatalf("published preflight %s: %v", declaration, err)
	}
}

// Keep the bridge usable from generation 1. Activation needs a separate review
// with Bridge Stable, N-1 and recovery evidence. Registration alone is safe.
func checkBridgePolicy(policy HubPolicy, compatibility func(db.MigrationTrack) db.CompatibilityPolicy) error {
	if policy.rules.Format != 1 {
		return fmt.Errorf("legacy launchers require format 1, got %d", policy.rules.Format)
	}
	if fromHub, fromManager := policy.MigrationGenerations(); fromHub != 0 || fromManager != 0 {
		return fmt.Errorf("cutover requires separate activation (Hub from %d, Manager from %d)", fromHub, fromManager)
	}
	for track, want := range map[db.MigrationTrack]db.GenerationRange{
		db.HubMigrationTrack():     {Min: 1, Max: 2},
		db.ManagerMigrationTrack(): {Min: 1, Max: 1},
	} {
		got := compatibility(track)
		if (got.Read.Min > 1 || got.Write.Min > 1) && policy.rules.Client.MinClientProtocol > 0 {
			return fmt.Errorf("cannot raise both the %s database floor and MinClientProtocol in one release", track)
		}
		if got.Track != track || got.Read != want || got.Write != want {
			return fmt.Errorf("%s: want read and write %+v, got %+v", track, want, got)
		}
	}
	return nil
}

func TestBridgePolicyGuard(t *testing.T) {
	registry := webBundleReviewRegistry()
	// Give the fixture a valid step on each track so even the activation
	// cases pass compilation and reach the release guard.
	step := db.RetireWebBundleReviews()
	step.Track = db.ManagerMigrationTrack()
	if err := registry.RegisterMigration(NewMigrationUnit(step, true)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, source string
		reject       bool
	}{
		{"registered but inactive", `{"format":1}`, false},
		{"config only", `{"format":1,"config":[{"path":"sample"}]}`, false},
		{"extensions only", `{"format":1,"extension_capabilities":{"sample":["feature"]}}`, false},
		{"Hub cutover", `{"format":1,"hub_from_generation":1}`, true},
		{"Manager cutover", `{"format":1,"manager_from_generation":1}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := compiledHubPolicy([]byte(tc.source), registry)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := ParseHubPolicy(raw)
			if err != nil {
				t.Fatal(err)
			}
			err = checkBridgePolicy(policy, db.CurrentCompatibility)
			if (err != nil) != tc.reject {
				t.Fatalf("guard for %s: got %v, reject=%t", raw, err, tc.reject)
			}
		})
	}
}

func TestBridgePolicyFloors(t *testing.T) {
	policy, err := ParseHubPolicy([]byte(`{"format":1}`))
	if err != nil {
		t.Fatal(err)
	}
	client := policy.WithClientFloors(0, 2)
	if err := checkBridgePolicy(client, db.CurrentCompatibility); err != nil {
		t.Fatalf("client floor alone: %v", err)
	}
	for _, track := range []db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()} {
		t.Run(track.String(), func(t *testing.T) {
			raised := func(current db.MigrationTrack) db.CompatibilityPolicy {
				p := db.CurrentCompatibility(current)
				if current == track {
					p.Write = db.GenerationRange{Min: 2, Max: 2}
				}
				return p
			}
			if err := checkBridgePolicy(policy, raised); err == nil {
				t.Fatal("accepted a higher Write.Min")
			}
			if err := checkBridgePolicy(client, raised); err == nil || !strings.Contains(err.Error(), "MinClientProtocol") {
				t.Fatalf("expected simultaneous database and client floor rejection, got %v", err)
			}
		})
	}
}

func TestHistoricalHubPreflight(t *testing.T) {
	// v0.16.0 shipped an undeclared policy but could read the format-only
	// declaration shipped by v0.17.0. Only the latter requests a preflight.
	for _, tc := range []struct {
		source   string
		declared bool
	}{
		{`{}`, false},
		{`{"format":1}`, true},
		{`{"format":1,"client":{}}`, true},
	} {
		policy, err := ParseHubPolicy([]byte(tc.source))
		if err != nil || policy.Declared() != tc.declared || !policy.Empty() {
			t.Errorf("parse %s: got %+v, %v", tc.source, policy, err)
		}
	}
	for _, source := range []string{
		`{"format":1,"unknown":false}`,
		`{"format":1,"client":{"unknown":0}}`,
		`{"format":1,"config":[{"path":"sample","unknown":true}]}`,
	} {
		if _, err := ParseHubPolicy([]byte(source)); err == nil {
			t.Errorf("accepted unknown preflight field in %s", source)
		}
	}
}

func TestCompiledHubPolicyRequiresRegisteredStep(t *testing.T) {
	if _, err := compiledHubPolicy([]byte(`{"format":1,"hub_from_generation":1}`), HubMigrationRegistry()); err != nil {
		t.Fatalf("explicit Web bundle review retirement: %v", err)
	}
	for _, source := range []string{
		`{"format":1,"hub_from_generation":2}`,
		`{"format":1,"manager_from_generation":1}`,
	} {
		if _, err := compiledHubPolicy([]byte(source), webBundleReviewRegistry()); err == nil {
			t.Errorf("accepted an unregistered predecessor or track in %s", source)
		}
	}
}

func TestCompiledHubPolicySource(t *testing.T) {
	for _, source := range []string{
		``, `{}`, `{"format":2}`, `{"format":1,"client":{}}`, `{"format":1,"client":null}`,
		`{"format":1,"client":{"min_client_protocol":2}}`, `{"format":1,"client":{"min_app_build":50}}`,
		`{"format":1,"hub_from_generation":1}`, `{"format":1,"config":[{"path":""}]}`,
	} {
		if _, err := compiledHubPolicy([]byte(source), Registry{}); err == nil {
			t.Errorf("accepted invalid compiled source %q", source)
		}
	}
	declaration, err := compiledHubPolicy([]byte(`{"format":1,"extensions":true,"config":[{"path":"sample"}]}`), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ParseHubPolicy(declaration)
	if err != nil || !policy.ReadsExtensions() || !policy.ReadsHubConfig() ||
		policy.rules.Client != (clientRule{MinAppBuild: proto.MinAppBuild, MinClientProtocol: proto.MinClientProtocol}) {
		t.Fatalf("compiled policy: %+v, %v", policy, err)
	}
}
