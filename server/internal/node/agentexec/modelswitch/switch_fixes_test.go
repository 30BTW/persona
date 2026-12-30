package modelswitch_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// Regression tests for the four W9-B3 post-merge regressions (follow-up to
// PR #35884). All are pure/deterministic: no sleep, no shell.

// TestSwitchNowElsewhereDecisionFillsIDOnce locks the single-format contract:
// the refusal names the real session id and never leaves a fmt verb artifact.
func TestSwitchNowElsewhereDecisionFillsIDOnce(t *testing.T) {
	const want = "session sess-9 runs in an agent runtime or is not a Claude Code agent Persona drives: it keeps its launcher"
	cases := []struct {
		name   string
		method string
		id     string
		params json.RawMessage
		want   string
	}{
		{"session.switch always refuses", "session.switch", "sess-9", nil, want},
		{"session.send with switch_now refuses", "session.send", "sess-9", json.RawMessage(`{"switch_now":true}`), want},
		{"session.send without switch_now passes", "session.send", "sess-9", json.RawMessage(`{"switch_now":false}`), ""},
		{"session.send malformed params passes", "session.send", "sess-9", json.RawMessage(`{not-json`), ""},
		{"unrelated method passes", "session.status", "sess-9", nil, ""},
		{"empty id is still formatted once", "session.switch", "", nil, strings.Replace(want, "sess-9", "", 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := modelswitch.SwitchNowElsewhereDecision(tc.method, tc.id, tc.params)
			if got != tc.want {
				t.Fatalf("decision = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "%!(EXTRA") || strings.Contains(got, "%!") {
				t.Fatalf("double formatting left a verb artifact: %q", got)
			}
		})
	}
}

// TestCheckSwitchConfigDirLogsRealID verifies the diagnostic keeps the session
// id instead of the hardcoded empty string.
func TestCheckSwitchConfigDirLogsRealID(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "projects", "proj-slug", "sess-7.jsonl")

	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if msg := modelswitch.CheckSwitchConfigDir("sess-7", transcript, "work", dir, false, logf); msg != "" {
		t.Fatalf("known=false must pass with an empty message, got %q", msg)
	}
	if len(logs) != 1 {
		t.Fatalf("want exactly one diagnostic log, got %d (%v)", len(logs), logs)
	}
	if !strings.Contains(logs[0], "session sess-7:") {
		t.Fatalf("log does not carry the real id: %q", logs[0])
	}
	if strings.Contains(logs[0], "session :") {
		t.Fatalf("log hardcodes an empty id: %q", logs[0])
	}

	// No transcript yet: nothing is logged and the check passes.
	logs = nil
	if msg := modelswitch.CheckSwitchConfigDir("sess-7", "", "work", dir, false, logf); msg != "" {
		t.Fatalf("empty transcript must pass, got %q", msg)
	}
	if len(logs) != 0 {
		t.Fatalf("empty transcript must not log, got %v", logs)
	}
}

// sourceCalls counts how often the lazy shell/probe callbacks run.
type sourceCalls struct {
	shellN int
	probeN int

	shellDir string
	shellOK  bool

	probeView modelswitch.ProbeView
	probeOK   bool
}

func (c *sourceCalls) shell() (string, bool) {
	c.shellN++
	return c.shellDir, c.shellOK
}

func (c *sourceCalls) probe() (modelswitch.ProbeView, bool) {
	c.probeN++
	return c.probeView, c.probeOK
}

// TestResolveClaudeConfigDirLazySources locks the pre-split on-demand evaluation:
// the login shell and launcher probe run only on the branches that need them.
func TestResolveClaudeConfigDirLazySources(t *testing.T) {
	home := t.TempDir()

	cases := []struct {
		name      string
		build     func(c *sourceCalls) modelswitch.ClaudeDirInput
		want      string
		wantOK    bool
		wantShell int
		wantProbe int
	}{
		{
			name: "session scope returns before either subprocess",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				return modelswitch.ClaudeDirInput{Home: home, SessionScopeOK: true, SessionScopeDir: "/scope",
					LoginShell: c.shell, Probe: c.probe}
			},
			want: "/scope", wantOK: true,
		},
		{
			name: "managed env dir returns before the shell",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				return modelswitch.ClaudeDirInput{Home: home, Managed: true, ManagedConfigSet: true, ManagedConfigDir: "/managed-cfg",
					LoginShell: c.shell, Probe: c.probe}
			},
			want: "/managed-cfg", wantOK: true,
		},
		{
			name: "plain claude start dir returns before the shell",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				return modelswitch.ClaudeDirInput{Home: home, IsPlainClaude: true, ClaudeStartDir: "/start-cfg",
					LoginShell: c.shell, Probe: c.probe}
			},
			want: "/start-cfg", wantOK: true,
		},
		{
			name: "managed without env falls back to the shell",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.shellDir, c.shellOK = "/shell-cfg", true
				return modelswitch.ClaudeDirInput{Home: home, Managed: true,
					LoginShell: c.shell, Probe: c.probe}
			},
			want: "/shell-cfg", wantOK: true, wantShell: 1,
		},
		{
			name: "plain claude without start dir falls back to the shell",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.shellDir, c.shellOK = "/shell-cfg", true
				return modelswitch.ClaudeDirInput{Home: home, IsPlainClaude: true,
					LoginShell: c.shell, Probe: c.probe}
			},
			want: "/shell-cfg", wantOK: true, wantShell: 1,
		},
		{
			name: "shell answered with no dir means ~/.claude",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.shellDir, c.shellOK = "", true
				return modelswitch.ClaudeDirInput{Home: home, Managed: true,
					LoginShell: c.shell, Probe: c.probe}
			},
			want: filepath.Join(home, ".claude"), wantOK: true, wantShell: 1,
		},
		{
			name: "generic launcher reads the probe env",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.probeView = modelswitch.ProbeView{Env: map[string]string{"CLAUDE_CONFIG_DIR": "/probe-cfg"}}
				c.probeOK = true
				return modelswitch.ClaudeDirInput{Home: home, Probe: c.probe}
			},
			want: "/probe-cfg", wantOK: true, wantProbe: 1,
		},
		{
			name: "probe unset marker means ~/.claude",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.probeView = modelswitch.ProbeView{Unset: []string{"CLAUDE_CONFIG_DIR"}}
				c.probeOK = true
				return modelswitch.ClaudeDirInput{Home: home, Probe: c.probe}
			},
			want: filepath.Join(home, ".claude"), wantOK: true, wantProbe: 1,
		},
		{
			name: "probe shell export is used",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.probeView = modelswitch.ProbeView{Shell: map[string]string{"CLAUDE_CONFIG_DIR": "/shell-export"}}
				c.probeOK = true
				return modelswitch.ClaudeDirInput{Home: home, Probe: c.probe}
			},
			want: "/shell-export", wantOK: true, wantProbe: 1,
		},
		{
			name: "probe with no dir falls back to ~/.claude",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.probeOK = true
				return modelswitch.ClaudeDirInput{Home: home, Probe: c.probe}
			},
			want: filepath.Join(home, ".claude"), wantOK: true, wantProbe: 1,
		},
		{
			name: "probe failure is unknown",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.probeOK = false
				return modelswitch.ClaudeDirInput{Home: home, Probe: c.probe}
			},
			want: "", wantOK: false, wantProbe: 1,
		},
		{
			name: "nil probe is unknown",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				return modelswitch.ClaudeDirInput{Home: home}
			},
			want: "", wantOK: false,
		},
		{
			name: "shell did not answer is unknown",
			build: func(c *sourceCalls) modelswitch.ClaudeDirInput {
				c.shellOK = false
				return modelswitch.ClaudeDirInput{Home: home, Managed: true, LoginShell: c.shell}
			},
			want: "", wantOK: false, wantShell: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := &sourceCalls{}
			dir, known := modelswitch.ResolveClaudeConfigDir(tc.build(calls))
			if dir != tc.want || known != tc.wantOK {
				t.Fatalf("Resolve = (%q, %v), want (%q, %v)", dir, known, tc.want, tc.wantOK)
			}
			if calls.shellN != tc.wantShell {
				t.Fatalf("login shell called %d times, want %d", calls.shellN, tc.wantShell)
			}
			if calls.probeN != tc.wantProbe {
				t.Fatalf("probe called %d times, want %d", calls.probeN, tc.wantProbe)
			}
		})
	}
}
