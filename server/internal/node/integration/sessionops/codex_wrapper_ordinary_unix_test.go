//go:build !windows

package sessionops_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An ordinary session starts through the wrappers people have (#40293) and, once its terminal is gone, goes back
// through the same one. The same scripts stay refused where Persona must understand them in full: read-only sessions
// and starts under the launch hook. The refusal names the script.
func TestOrdinaryCodexStartsThroughUnverifiedWrappers(t *testing.T) {
	pnpm := func(name string) string {
		body, err := os.ReadFile(filepath.Join(codexWrapperFixtureDir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, tc := range []struct{ name, wrapper string }{
		{"pnpm 9", pnpm("pnpm-9.sh")},
		{"pnpm 10", pnpm("pnpm-10.sh")},
		{"pnpm 12", pnpm("pnpm-12.sh")},
		{"asdf", "#!/usr/bin/env bash\n# asdf-plugin: codex 1.0.0\nexec /opt/asdf/bin/asdf exec \"codex\" \"$@\" # asdf_allow: ' asdf '\n"},
		{"env file", "#!/bin/sh\n. \"$HOME/.codex.env\"\nexec \"$REAL_CODEX\" \"$@\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(home, ".local", "bin")
			// No other codex is on PATH: the start must go through the wrapper.
			realCodex := writeVerifiedFakeCodexCLI(t, filepath.Join(home, "opt"), filepath.Join(home, "opt", "bin", "codex"))
			writeTestExecutable(t, filepath.Join(bin, "codex"), strings.ReplaceAll(tc.wrapper, "$REAL_CODEX", realCodex), 0o755)
			writeShellRCs(t, home, "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

			const thread = "019c1c00-0000-7000-8000-00000000c0de"
			fh := startTestFakeHerdr(t, proj, thread)
			fh.onStart = func([]string) { writeStartedRollout(t, home, proj, thread, "hello") }
			peer, _ := startCodexWrapperNodePeer(t, home)
			if row := callLaunchersList(t, peer)["codex"]; !row.ReadonlyUnsupported {
				t.Fatalf("codex row = %+v, want ReadonlyUnsupported", row)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			codexHome := filepath.Join(home, ".codex")
			var out map[string]any
			if err := peer.Call(ctx, "node.configure", map[string]any{
				"codex":           map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false},
				"herdr_autostart": false,
			}, &out); err != nil {
				t.Fatal(err)
			}

			start := map[string]any{"cwd": proj, "launcher": "codex", "prompt": "hello"}
			readonly := map[string]any{"cwd": proj, "launcher": "codex", "prompt": "hello", "permission_mode": "plan"}
			wantWrapperRefusal(t, peer.Call(ctx, "session.start", readonly, &out), "readonly_unsupported", "wrapper_unverified", "~/.local/bin/codex")
			t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "/bin/true")
			wantWrapperRefusal(t, peer.Call(ctx, "session.start", start, &out), "codex_launcher", "wrapper_hook", "~/.local/bin/codex")
			t.Setenv("PERSONA_LAUNCH_EXEC_HOOK", "")
			if got := fh.starts(); len(got) != 0 {
				t.Fatalf("a refused start ran %q", got)
			}

			var started struct {
				Session proto.Session `json:"session"`
			}
			if err := peer.Call(ctx, "session.start", start, &started); err != nil {
				t.Fatalf("ordinary session.start: %v", err)
			}
			if started.Session.SessionID != thread {
				t.Fatalf("started session = %q, want %q", started.Session.SessionID, thread)
			}

			fh.closeAgent(t, ctx, peer, thread)
			if err := peer.Call(ctx, "session.start", map[string]any{"resume_session_id": thread, "launcher": "codex"}, &out); err != nil {
				t.Fatalf("resume through the same wrapper: %v", err)
			}
			got := fh.starts()
			if len(got) != 2 || got[0][0] != "codex" || got[1][0] != "codex" || !slices.Contains(got[1], "resume") {
				t.Fatalf("started argvs = %q, want a start and a resume through codex", got)
			}
		})
	}
}

func (f *testFakeHerdr) starts() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.startArgvs)
}

// closeAgent takes the agent out of its pane until the next start, and waits for the node to see that.
func (f *testFakeHerdr) closeAgent(t *testing.T, ctx context.Context, peer *rpc.Peer, thread string) {
	t.Helper()
	f.mu.Lock()
	f.hideAgent = true
	f.onStart = func([]string) {
		f.mu.Lock()
		f.hideAgent = false
		f.mu.Unlock()
	}
	f.mu.Unlock()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := peer.Call(ctx, "sessions.list", map[string]any{}, &list); err != nil {
			t.Fatalf("sessions.list: %v", err)
		}
		if slices.ContainsFunc(list.Sessions, func(s proto.Session) bool { return s.SessionID == thread && s.PaneID == "" }) {
			return
		}
		<-tick.C
	}
}

// writeStartedRollout is what Codex records once it runs with its first message.
func writeStartedRollout(t *testing.T, home, cwd, thread, prompt string) {
	t.Helper()
	at := time.Now().UTC()
	dir := filepath.Join(home, ".codex", "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Error(err)
		return
	}
	var body []byte
	for _, line := range []map[string]any{
		{"timestamp": at.Format(time.RFC3339Nano), "type": "session_meta",
			"payload": map[string]any{"id": thread, "cwd": cwd, "originator": "codex-tui", "source": "cli", "cli_version": "0.170.0"}},
		{"timestamp": at.Format(time.RFC3339Nano), "type": "event_msg",
			"payload": map[string]any{"type": "item_completed", "item": map[string]any{
				"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": prompt}},
			}}},
	} {
		b, _ := json.Marshal(line)
		body = append(append(body, b...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl"), body, 0o600); err != nil {
		t.Error(err)
	}
}
