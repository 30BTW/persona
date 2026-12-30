package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

// The usage probe's agy wrapper command keeps the file sign-in the other agy
// sessions use (#19904).
func TestAgyUsageCommandKeepsFileSignIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell path")
	}
	home := t.TempDir()
	dataDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "antigravity-oauth-token"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	t.Setenv(agy.FileSignInEnv, "")
	os.Unsetenv(agy.FileSignInEnv)

	n := newTestNode(t, home, t.TempDir())
	launcher := agyLauncher{name: "agy", path: "/bin/true"}
	dir := t.TempDir()
	cmd := n.usageWin.agyUsageCommand(context.Background(), launcher, "log", dir)
	var values []string
	for _, kv := range cmd.Env {
		if v, ok := strings.CutPrefix(kv, agy.FileSignInEnv+"="); ok {
			values = append(values, v)
		}
	}
	if !slices.Contains(values, "1") {
		t.Errorf("token file env = %v, want 1", values)
	}
	if !slices.Contains(cmd.Env, "PWD="+dir) {
		t.Errorf("command env must carry PWD=%s: %v", dir, cmd.Env)
	}

	if err := os.Remove(filepath.Join(dataDir, "antigravity-oauth-token")); err != nil {
		t.Fatal(err)
	}
	cmd = n.usageWin.agyUsageCommand(context.Background(), launcher, "log", dir)
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, agy.FileSignInEnv+"=") {
			t.Errorf("without token file command must not set %s: %q", agy.FileSignInEnv, kv)
		}
	}
}
