//go:build !node_shard || node_claude

package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"context"
	"os"
	"path/filepath"
	"testing"
)

// Pure global-config resolution, onboarding verdict and block-hint tests live in
// agentexec/claude/onboarding_rules_test.go; this test covers *Node's known
// Claude profile directory integration.

// A launcher can pin another CLAUDE_CONFIG_DIR: an onboarded profile keeps the default config's missing flag from
// blocking the check; a profile that is itself unfinished still blocks.
func TestClaudeOnboardingMultipleProfiles(t *testing.T) {
	home := t.TempDir()
	profile := t.TempDir()
	n := &Node{home: home}
	testSetScan(n, func() map[int]claude.ProcEnv { return nil }) // no real process scan in a unit test
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_CODE_CUSTOM_OAUTH_URL", "")

	// The default profile never finished setup (exists on disk, so no shell probe runs).
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	testSetKnown(n, []string{profile})

	// The pinned profile is fresh too: block.
	if ready, known := n.claudeOnboardingReady(context.Background()); !known || ready {
		t.Fatalf("two fresh profiles: ready=%v known=%v, want not ready, known", ready, known)
	}

	// Another profile finished its setup: do not block on the default's verdict.
	if err := os.WriteFile(filepath.Join(profile, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ready, known := n.claudeOnboardingReady(context.Background()); known || !ready {
		t.Fatalf("an onboarded profile exists: ready=%v known=%v, want unknown (not blocking)", ready, known)
	}
}
