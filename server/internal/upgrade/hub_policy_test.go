package upgrade

import (
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPublishedHubPolicyKeepsBothGenerations(t *testing.T) {
	declaration, err := PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ParseHubPolicy(declaration)
	if err != nil || policy.rules.Format != 1 || policy.rules.HubFrom != 0 {
		t.Fatalf("expected format 1 without a Hub cutover: %s, %v", declaration, err)
	}
	compatibility := db.CurrentCompatibility(db.HubMigrationTrack())
	if !compatibility.SupportsWritesAt(1) || !compatibility.SupportsWritesAt(2) {
		t.Fatalf("expected read and write support for Hub generations 1 and 2: %+v", compatibility)
	}
	if _, err := compiledHubPolicy([]byte(`{"format":1,"hub_from_generation":1}`), HubMigrationRegistry()); err != nil {
		t.Fatalf("explicit Web bundle review retirement: %v", err)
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
