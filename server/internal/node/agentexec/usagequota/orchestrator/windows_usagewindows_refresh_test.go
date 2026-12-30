//go:build !node_shard || node_launcher

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// usage.windows.refresh runs a polling round before it answers; usage.windows answers what the last round kept.
func TestUsageWindowsRefreshAnswersANewRound(t *testing.T) {
	useFakeClaudeUsageCLI(t)

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	nodeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nodeDir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	drop := func(used int) {
		t.Helper()
		data := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":%d,"resets_at":%d}},"persona_account":{"email":"me@example.com","plan":"max"}}`, used, now.Add(2*time.Hour).Unix())
		if err := os.WriteFile(filepath.Join(nodeDir, "usage", "claude-work.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	drop(25)

	n := &Node{home: home, dir: nodeDir, cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	used := func(snap proto.UsageSnapshot) float64 {
		t.Helper()
		if len(snap.Accounts) != 1 || len(snap.Accounts[0].Windows) != 1 {
			t.Fatalf("snapshot: %+v", snap)
		}
		if d := snap.Accounts[0].Details; d == nil || d.Email != "me@example.com" || d.Plan != "max" {
			t.Fatalf("details: %+v", snap.Accounts[0])
		}
		return snap.Accounts[0].Windows[0].UsedPercent
	}
	if got := used(n.usageSnapshot()); got != 25 {
		t.Fatalf("first answer: %v", got)
	}
	drop(70)
	if got := used(n.usageSnapshot()); got != 25 {
		t.Fatalf("usage.windows answers the kept snapshot: %v", got)
	}
	snap, err := n.usageWindowsRefresh(t.Context(), struct{}{})
	if err != nil || used(snap) != 70 {
		t.Fatalf("refresh: %+v %v", snap, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := n.usageWindowsRefresh(ctx, struct{}{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a dropped round is an error: %v", err)
	}

	n.setUsageWindows(false)
	if snap, err := n.usageWindowsRefresh(t.Context(), struct{}{}); err != nil || snap.Enabled || len(snap.Accounts) != 0 {
		t.Fatalf("off: %+v %v", snap, err)
	}
}
