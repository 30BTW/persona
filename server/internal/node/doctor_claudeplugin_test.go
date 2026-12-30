package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestClaudePluginAutoAndSafeDirs(t *testing.T) {
	if want := slices.Contains([]string{"darwin", "windows", "linux"}, runtime.GOOS); claudePluginAuto != want {
		t.Fatalf("automatic installation = %v, want %v", claudePluginAuto, want)
	}
	home := filepath.Join(string(filepath.Separator), "home", "me")
	for _, dir := range []string{os.TempDir(), "/tmp/claude", "/private/tmp/claude", "/var/folders/claude", filepath.Join(home, "tmp-test"), filepath.Join(home, "test-temp")} {
		if !isTempClaudeDir(dir) {
			t.Errorf("temporary profile accepted: %s", dir)
		}
	}
	def, work, data := filepath.Join(home, ".claude"), filepath.Join(home, "work"), filepath.Join(home, ".persona")
	if got := claudePluginDirs(home, data, "/tmp/claude", "~/work", work, def, filepath.Join(data, "profile"), data, "/tmp/claude"); !slices.Equal(got, []string{def, work}) {
		t.Fatalf("directories = %v", got)
	}
}

func TestCCPluginRequestRefreshesUnknownPID(t *testing.T) {
	if !slices.Contains([]string{"darwin", "windows", "linux"}, runtime.GOOS) {
		t.Skip("peer PID unavailable")
	}
	n, _, _ := herdrNode(t)
	profile := t.TempDir()
	writeOutsideClaude(t, profile, sidA, "cli", "idle", nil, nil)
	var scans atomic.Int64
	testSetScan(
		// ordinary discovery must not bypass this fresh cache
		n, func() map[int]claude.ProcEnv {
			scans.Add(1)
			return map[int]claude.ProcEnv{os.Getpid(): {ConfigDir: filepath.Join(profile, ".claude"), Cmd: true}}
		})
	client := pluginSocket(t, n)
	if status, out := pluginPost(t, client, "ack", map[string]any{"session_id": sidA}); status != http.StatusOK {
		t.Fatalf("unknown PID was not refreshed: %d %v", status, out)
	}
	for range 3 {
		if status, out := pluginPost(t, client, "ack", map[string]any{"session_id": sidB}); status != http.StatusForbidden || out["error"] != "not_this_session" {
			t.Fatalf("session mismatch accepted: %d %v", status, out)
		}
	}
	if scans.Load() != 1 {
		t.Fatalf("refresh was not rate limited: %d scans", scans.Load())
	}
	n.ccPlugins.Refreshed.Store(time.Now().Add(-3 * time.Second).UnixNano())
	pluginPost(t, client, "ack", map[string]any{"session_id": sidB})
	if scans.Load() != 2 {
		t.Fatalf("refresh did not resume after cooldown: %d scans", scans.Load())
	}
}
