package node

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
)

func writeClaudeUsageFixture(t *testing.T, dir, kind, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "fixture-"+kind), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeCLIUsageRunsThroughLoginShellWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX interactive shell rc files")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prevCmd := claudeUsageCommand
	claudeUsageCommand = nil // use the owner's login-shell builder bound to the real shell
	t.Cleanup(func() { claudeUsageCommand = prevCmd })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	customDir := filepath.Join(home, ".claude-work")
	for _, d := range []string{defaultDir, customDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Write both .zshrc and .bashrc so loginShellProgram() finds the shell function wrapper on zsh and bash hosts.
	rc := "echo 'rc-welcome-banner'\n" +
		"export CLAUDE_CONFIG_DIR=/should/be/overridden\n" +
		"claude() {\n" +
		"  PERSONA_TEST_CLAUDE_WRAPPER=1 " + shellQuote(binary) + " -- \"$@\"\n" +
		"}\n"
	for _, name := range []string{".zshrc", ".bashrc"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_USAGE_CLI", "1")
	t.Setenv("PERSONA_TEST_REQUIRE_WRAPPER", "1")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	now := time.Now().UTC().Truncate(time.Second)

	// Default dir: wrapper-gated get_usage returns rate_limits: null, falling back to -p /usage through the wrapper.
	writeClaudeUsageFixture(t, defaultDir, "control", `{"subscription_type":"max","rate_limits_available":true,"rate_limits":null}`)
	writeClaudeUsageFixture(t, defaultDir, "print", fmt.Sprintf("[wrapper] ok\n[{\"type\":\"assistant\",\"usage_report\":{\"session\":{\"total_cost_usd\":0,\"total_api_duration_ms\":0},\"rate_limits\":{\"limits\":[{\"kind\":\"session\",\"percent\":41,\"resets_at\":%q}]}}},{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"\"}]\n",
		now.Add(2*time.Hour).Format(time.RFC3339),
	))
	// Custom dir: direct get_usage through the same wrapper.
	writeClaudeUsageFixture(t, customDir, "control", fmt.Sprintf(`{"subscription_type":"pro","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":23,"resets_at":%q}}}`,
		now.Add(3*time.Hour).Format(time.RFC3339),
	))

	n := &Node{home: home, dir: t.TempDir()}
	WithUsageWindowClock(func() time.Time { return now })(n)
	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	testSetKnown(n, []string{customDir})

	n.quotaWindows().Refresh(t.Context(), orchestrator.Scheduled)
	if envSeen, err := os.ReadFile(filepath.Join(defaultDir, "fixture-config-dir-env")); err != nil || string(envSeen) != "<unset>" {
		t.Errorf("default dir CLAUDE_CONFIG_DIR = %q (err %v), want <unset>", string(envSeen), err)
	}
	if envSeen, err := os.ReadFile(filepath.Join(customDir, "fixture-config-dir-env")); err != nil || string(envSeen) != customDir {
		t.Errorf("custom dir CLAUDE_CONFIG_DIR = %q (err %v), want %q", string(envSeen), err, customDir)
	}
	snap := n.quotaWindows().Snapshot()
	if len(snap.Accounts) != 2 {
		t.Fatalf("expected 2 Claude accounts via login shell wrapper, got %+v", snap.Accounts)
	}
	var gotMax, gotPro bool
	for _, a := range snap.Accounts {
		if a.Name == "Claude Max" && a.Plan == "max" && len(a.Windows) == 1 && a.Windows[0].UsedPercent == 41 {
			gotMax = true
		}
		if a.Name == "Claude Pro" && a.Plan == "pro" && len(a.Windows) == 1 && a.Windows[0].UsedPercent == 23 {
			gotPro = true
		}
	}
	if !gotMax || !gotPro {
		t.Fatalf("unexpected accounts from login shell wrapper: %+v", snap.Accounts)
	}
}

// The probe's claude ends on the end of its input, as Claude Code does, so it removes its own sessions/<pid>.json:
// killed at once it left a file per probe in every config directory. And what it writes there is not activity: timed
// from its start, its own file made each directory look active at the next round, probed every five minutes for good
// (#19447). A claude of the user's still is.
