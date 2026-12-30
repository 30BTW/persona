package orchestrator

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Snapshot collection used to leave Claude config-dir discovery lazy: it only
// ran when a single unnamed status-line drop needed local plan enrichment.
// Unconditional discovery on every snapshot regressed that behavior.
func TestSnapshotDoesNotDiscoverClaudeDirsWithoutStatusDrop(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	n := newTestNode(t, home, dir)

	calls := 0
	n.usageWin.sources.claudeDirs = func() []string {
		calls++
		return []string{filepath.Join(home, ".claude")}
	}

	if err := os.MkdirAll(filepath.Join(dir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	n.usageWin.Snapshot()
	if calls != 0 {
		t.Fatalf("claudeDirs called %d times on a snapshot with no status drop, want 0", calls)
	}
}

// A single unnamed status drop plus exactly one config dir still triggers the
// one lazy discovery and enriches the plan, preserving the old snapshot path.
func TestSnapshotLazilyEnrichesSingleClaudeStatusDrop(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	dropBody := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":25,"resets_at":%d}}}`, now.Add(2*time.Hour).Unix())

	home := t.TempDir()
	dir := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"planDisplayName":"Ultra"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "usage", "claude.json"), []byte(dropBody), 0o600); err != nil {
		t.Fatal(err)
	}

	n := newTestNode(t, home, dir)
	calls := 0
	n.usageWin.sources.claudeDirs = func() []string {
		calls++
		return []string{defaultDir}
	}

	snap := n.usageWin.Snapshot()
	if calls != 1 {
		t.Fatalf("claudeDirs called %d times, want exactly 1 for one unnamed drop", calls)
	}
	var got *proto.UsageNodeAccount
	for i := range snap.Accounts {
		if snap.Accounts[i].SourceKey == "claude:claude.json" {
			got = &snap.Accounts[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("status drop account missing from snapshot: %+v", snap.Accounts)
	}
	if got.Plan != "ultra" {
		t.Fatalf("plan = %q, want ultra", got.Plan)
	}
}
