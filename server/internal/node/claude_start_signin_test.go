package node

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The stable start refusal code for a terminal Claude launcher whose authoritative `claude auth status --json`
// answer is loggedIn:false. It is intentionally distinct from a turn's generic not_logged_in: the start never opened
// a pane or delivered the first message, and the client can offer sign-in or another signed-in launcher.
const claudeStartNotLoggedInCode = "claude_not_logged_in"

// useSignedInClaudeProbe isolates restart tests from the developer machine's Claude login and CLI version.
func useSignedInClaudeProbe(t *testing.T) {
	t.Helper()
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":true,"authMethod":"api_key_helper","apiProvider":"firstParty"}'; exit 0 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
}

// A plain default Claude profile that is signed out must be refused before the start opens a tab, types the launch
// command, or sends the first prompt. The probe is the same zero-model status command the launcher health check uses.
func TestClaudeStartSignedOutGateBeforeTabAndFirstPrompt(t *testing.T) {
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'; exit 1 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
	n, f, cwd := herdrNode(t)
	n.claudeV.set("2.1.308")
	// The gate returns before readiness; these keep the pre-fix path from waiting minutes in the RED run.
	n.claudeStart = 100 * time.Millisecond
	n.claudeReady = 100 * time.Millisecond
	startHerdr(f, "w1:p2", proto.StatusIdle)

	_, err := request(t, n, "session.start", map[string]any{
		"session_id":   "11111111-2222-4333-8444-555555555555",
		"cwd":          cwd,
		"workspace_id": "w1",
		"launcher":     "claude",
		"agent_type":   "claude",
		"prompt":       "do the task",
	})
	if err == nil {
		t.Fatal("session.start accepted a signed-out Claude launcher")
	}
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode {
		t.Fatalf("refusal code = %q, want %q (error: %v)", code, claudeStartNotLoggedInCode, err)
	}
	if msg := err.Error(); !strings.Contains(msg, "claude auth login") || !strings.Contains(msg, "claude") {
		t.Fatalf("refusal does not name the launcher and sign-in command: %q", msg)
	}
	if data["delivered"] != "none" || data["retryable"] != false || data["launcher"] != "claude" {
		t.Fatalf("refusal data = %#v, want delivered=none retryable=false launcher=claude", data)
	}
	if drove := f.trace("pane.send_input", "pane.send_keys", "agent.prompt"); len(drove) != 0 {
		t.Fatalf("the signed-out start drove the terminal:\n  %s", strings.Join(drove, "\n  "))
	}
	if tabs := f.trace("tab.create", "workspace.create", "pane.create"); len(tabs) != 0 {
		t.Fatalf("the signed-out start opened a terminal tab:\n  %s", strings.Join(tabs, "\n  "))
	}
}

// The Allow All restart path quits the running Claude before resuming it with --resume and
// --permission-mode bypassPermissions. A signed-out profile must be refused before that quit, so the
// existing session is not destroyed and the resumed process never receives the queued first message.
func TestClaudeStartSignedOutGateBlocksAllowAllRestartBeforeQuit(t *testing.T) {
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'; exit 1 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	knownProcess(t, n, 4101)
	quitsToShell(f, cwd)

	err := n.restartInMode(context.Background(), sidA, proto.ModeBypass)
	if err == nil {
		t.Fatal("Allow All restart accepted a signed-out Claude profile")
	}
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode {
		t.Fatalf("restart refusal code = %q, want %q (error: %v)", code, claudeStartNotLoggedInCode, err)
	}
	if msg := err.Error(); !strings.Contains(msg, "claude auth login") || !strings.Contains(msg, "claude") {
		t.Fatalf("restart refusal does not name the launcher and sign-in command: %q", msg)
	}
	if data["delivered"] != "none" || data["retryable"] != false || data["launcher"] != "claude" {
		t.Fatalf("restart refusal data = %#v, want delivered=none retryable=false launcher=claude", data)
	}
	if keys := f.trace("pane.send_keys"); len(keys) != 0 {
		t.Fatalf("the signed-out restart quit the running agent before the gate:\n  %s", strings.Join(keys, "\n  "))
	}
	if typed := restartTyped(f); typed != "" {
		t.Fatalf("the signed-out restart typed a resume command: %q", typed)
	}
	if drove := f.trace("pane.send_input", "pane.send_text", "agent.prompt"); len(drove) != 0 {
		t.Fatalf("the signed-out restart drove the terminal:\n  %s", strings.Join(drove, "\n  "))
	}
	if tabs := f.trace("tab.create", "workspace.create", "pane.create", "tab.close", "pane.close"); len(tabs) != 0 {
		t.Fatalf("the signed-out restart changed terminal tabs:\n  %s", strings.Join(tabs, "\n  "))
	}
}

// Picking Allow All for a running Claude whose profile the probe authoritatively reports signed out must answer
// session.modes with the structured sign-in refusal synchronously, before the restart is queued: no waiting restart
// row, no BypassPending row, no Ctrl+C and no resumed command. The later async restart gate stays as a race defense.
func TestClaudeStartSignedOutGateBlocksAllowAllPickBeforeQueue(t *testing.T) {
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'; exit 1 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
	n, f, _, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	knownProcess(t, n, 4101)
	quitsToShell(f, cwd)
	n.claudeV.set("2.1.308")
	n.claudeStart = 100 * time.Millisecond
	n.claudeReady = 100 * time.Millisecond

	err := pick(t, n, map[string]any{"permission_mode": proto.ModeBypass})
	if err == nil {
		t.Fatal("Allow All pick accepted a signed-out Claude profile")
	}
	code, data := refusalOf(t, err)
	if code != claudeStartNotLoggedInCode {
		t.Fatalf("refusal code = %q, want %q (error: %v)", code, claudeStartNotLoggedInCode, err)
	}
	if msg := err.Error(); !strings.Contains(msg, "claude auth login") {
		t.Fatalf("refusal does not name the sign-in command: %q", msg)
	}
	if data["delivered"] != "none" || data["retryable"] != false {
		t.Fatalf("refusal data = %#v, want delivered=none retryable=false", data)
	}
	if n.switches().restartMode(sidA) != "" {
		t.Fatal("a restart was queued despite the synchronous signed-out gate")
	}
	if rowOf(t, n, sidA).BypassPending {
		t.Fatal("the session row says an Allow All restart waits")
	}
	if drove := f.trace("pane.send_keys", "pane.send_input", "pane.send_text", "agent.prompt"); len(drove) != 0 {
		t.Fatalf("the pick drove the terminal before the gate:\n  %s", strings.Join(drove, "\n  "))
	}
	if restartTyped(f) != "" {
		t.Fatalf("a resume command was typed: %q", restartTyped(f))
	}
	if tabs := f.trace("tab.create", "workspace.create", "pane.create", "tab.close", "pane.close"); len(tabs) != 0 {
		t.Fatalf("tabs changed before the gate:\n  %q", strings.Join(tabs, "\n  "))
	}
}

// Only an authoritative loggedIn:false answer closes the gate. A healthy login, unreadable JSON,
// an old CLI without auth status, a timeout and any other unknown probe state must fail open so an
// auth-probe problem cannot block a start that the terminal readiness path can still handle.
func TestClaudeStartSignInGateFailsOpenOnUncertainProbe(t *testing.T) {
	tests := []struct {
		name    string
		version string
		timeout time.Duration
		script  string
	}{
		{
			name:    "signed in",
			version: "2.1.308",
			script: fakeClaudeSignedIn + `  *" --version"*) echo '2.1.308' ;;
esac
`,
		},
		{
			name:    "unreadable output",
			version: "2.1.308",
			script: `case " $* " in
  *" auth status "*) printf 'banner\nnot-json\n'; exit 0 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`,
		},
		{
			name:    "missing loggedIn field",
			version: "2.1.308",
			script: `case " $* " in
  *" auth status "*) echo '{"authMethod":"none"}'; exit 0 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`,
		},
		{
			name:    "old cli without auth status",
			version: "2.1.30",
			script: `case " $* " in
  *" auth status "*) echo 'unsupported' ;;
  *" --version"*) echo '2.1.30' ;;
esac
`,
		},
		{
			name:    "probe timeout",
			version: "2.1.308",
			timeout: 20 * time.Millisecond,
			script: `case " $* " in
  *" auth status "*) sleep 1 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeClaudeHomeBash(t, tc.script)
			n, _, _ := herdrNode(t)
			n.claudeV.set(tc.version)
			oldTimeout := claudeAuthTimeout
			if tc.timeout != 0 {
				claudeAuthTimeout = tc.timeout
			}
			t.Cleanup(func() { claudeAuthTimeout = oldTimeout })

			if err := n.claudeStartSignInRefusal(context.Background(), "claude", modelExecution{}); err != nil {
				t.Fatalf("the gate refused an uncertain or healthy probe: %v", err)
			}
		})
	}
}
