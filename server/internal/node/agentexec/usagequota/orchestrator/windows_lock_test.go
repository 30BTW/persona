package orchestrator

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The snapshot releases the quota mutex while filesystem collection runs, so
// a concurrent disable can proceed and the lock is never held across IO.
func TestSnapshotDoesNotHoldLockDuringCollection(t *testing.T) {
	n := newTestNode(t, t.TempDir(), t.TempDir())
	slowHome := filepath.Join(t.TempDir(), ".codex")
	if err := os.MkdirAll(slowHome, 0o700); err != nil {
		t.Fatal(err)
	}
	n.codices.config.Homes = []string{slowHome}
	entered := make(chan struct{})
	release := make(chan struct{})
	n.blockHome = slowHome
	n.entered = entered
	n.release = release

	snapDone := make(chan proto.UsageSnapshot, 1)
	go func() { snapDone <- n.usageWin.Snapshot() }()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot never entered blocked home probe")
	}

	if !n.usageWin.mu.TryLock() {
		t.Fatal("snapshot held quota mutex during collection")
	}
	n.usageWin.mu.Unlock()
	n.usageWin.SetEnabled(false)

	close(release)
	select {
	case snap := <-snapDone:
		if len(snap.Accounts) != 0 || snap.Enabled {
			t.Fatalf("snapshot re-populated disabled state: %+v", snap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot did not finish after unblock")
	}
}

// A runtime report arriving while a snapshot collects is merged, not dropped.
func TestSnapshotDoesNotClobberConcurrentRuntimeUsage(t *testing.T) {
	n := newTestNode(t, t.TempDir(), t.TempDir())
	now := time.Now().UTC()
	rolloutDir := filepath.Join(n.codexHome(), "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resetAt := now.Add(2 * time.Hour).Unix()
	line := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":42,"window_minutes":300,"resets_at":%d}}}}`+"\n", now.Format(time.RFC3339), resetAt)
	if err := os.WriteFile(filepath.Join(rolloutDir, "rollout-2026-12-03T00-00-00-e2000000-0000-4000-8000-000000000001.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	slowHome := filepath.Join(t.TempDir(), ".codex")
	if err := os.MkdirAll(slowHome, 0o700); err != nil {
		t.Fatal(err)
	}
	n.codices.config.Homes = []string{slowHome}
	entered := make(chan struct{})
	release := make(chan struct{})
	n.blockHome = slowHome
	n.entered = entered
	n.release = release

	snapDone := make(chan proto.UsageSnapshot, 1)
	go func() { snapDone <- n.usageWin.Snapshot() }()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot never entered blocked home probe")
	}
	if !n.usageWin.mu.TryLock() {
		t.Fatal("snapshot held quota mutex during collection")
	}
	n.usageWin.mu.Unlock()

	payload := fmt.Sprintf(`{"provider":"opencode","name":"OpenCode","account_key":"acct-1","sampled_at":%q,"windows":[{"window_minutes":300,"used_percent":17,"resets_at":%q}]}`,
		now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	n.usageWin.AcceptRuntimeReport(RuntimeReport{runtime: "opencode"}, []byte(payload), now)

	close(release)
	snap := <-snapDone
	if !containsProvider(snap.Accounts, "opencode") {
		t.Fatalf("snapshot dropped concurrent runtime sample: %+v", snap)
	}
	if !containsProvider(snap.Accounts, "codex") {
		t.Fatalf("snapshot missed local Codex rollout sample: %+v", snap)
	}
}

func containsProvider(accounts []proto.UsageNodeAccount, provider string) bool {
	for _, a := range accounts {
		if a.Provider == provider {
			return true
		}
	}
	return false
}

// The live-process directory map is released before resolving symlinks.
func TestClaudeDirActiveSinceReleasesMutexBeforeRealPath(t *testing.T) {
	n := newTestNode(t, t.TempDir(), t.TempDir())
	pidDir := filepath.Join(t.TempDir(), "claude-profile")
	n.cdirs.mu.Lock()
	n.cdirs.byPID = map[string]string{"424242": pidDir}
	n.cdirs.mu.Unlock()

	sawUnlocked := false
	n.realPathHook = func(p string) string {
		if n.cdirs.mu.TryLock() {
			sawUnlocked = true
			n.cdirs.mu.Unlock()
		} else {
			t.Fatal("claude directory mutex held across realpath syscall")
		}
		return testRealPath(p)
	}

	if !n.usageWin.claudeDirActiveSince(t.TempDir(), testRealPath(pidDir), time.Now()) {
		t.Fatal("expected claudeDirActiveSince to match the live PID directory")
	}
	if !sawUnlocked {
		t.Fatal("realpath hook was never invoked")
	}
}
