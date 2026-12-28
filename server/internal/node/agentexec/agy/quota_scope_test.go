package agy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func testStampResolver() StampResolver {
	return func(tokenPath string) string {
		return EffectiveSignInStampWith(tokenPath, nil, RuntimeGOOS, KeychainStampFn)
	}
}

func TestNodeRuntimeQuotaScopeFollowsAgyAccountSignIn(t *testing.T) {
	home := t.TempDir()
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(agyDir, LegacyTokenFile)
	scope := func() string {
		return RuntimeQuotaScope(RuntimeID, AgentName, agyDir, testStampResolver())
	}

	if err := os.WriteFile(tokenPath, []byte(`{"id_token_email":"a@example.com","refresh_token":"rt-a","access_token":"at-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	scopeA1 := scope()

	// Access-token refresh of the same account keeps the quota scope stable.
	if err := os.WriteFile(tokenPath, []byte(`{"id_token_email":"a@example.com","refresh_token":"rt-a","access_token":"at-2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	scopeA2 := scope()
	if scopeA1 != scopeA2 {
		t.Fatalf("same account access-token refresh changed quota scope: %q != %q", scopeA1, scopeA2)
	}
	if !proto.MatchesRuntimeQuotaScope(scopeA1, RuntimeID, AgentName) {
		t.Fatalf("signed-in scope %q does not match runtime:agy base scope", scopeA1)
	}
	if scopeA1 == proto.RuntimeQuotaScope(RuntimeID, AgentName) {
		t.Fatalf("signed-in scope %q equals bare unscoped value", scopeA1)
	}

	// Switching accounts produces a distinct quota scope that still matches runtime:agy.
	if err := os.WriteFile(tokenPath, []byte(`{"id_token_email":"b@example.com","refresh_token":"rt-b","access_token":"at-3"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	scopeB := scope()
	if scopeB == scopeA1 {
		t.Fatalf("account switch kept same quota scope %q", scopeB)
	}
	if !proto.MatchesRuntimeQuotaScope(scopeB, RuntimeID, AgentName) {
		t.Fatalf("switched-account scope %q does not match runtime:agy base scope", scopeB)
	}
}

func TestRuntimeQuotaScopeWithoutHomeOrExplicitKeyIsBare(t *testing.T) {
	resolve := testStampResolver()
	if got := RuntimeQuotaScope(RuntimeID, AgentName, "", resolve); got != proto.RuntimeQuotaScope(RuntimeID, AgentName) {
		t.Fatalf("empty data root scope %q", got)
	}
	t.Setenv("GEMINI_API_KEY", "explicit")
	dir := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	if got := RuntimeQuotaScope(RuntimeID, AgentName, dir, resolve); got != proto.RuntimeQuotaScope(RuntimeID, AgentName) {
		t.Fatalf("explicit key scope %q", got)
	}
}
