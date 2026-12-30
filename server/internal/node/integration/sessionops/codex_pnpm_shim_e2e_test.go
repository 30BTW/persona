//go:build !windows

package sessionops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// codexWrapperFixtureDir is the real pnpm shim corpus owned by the codexwrapper
// package; the wrapper start/resume/archive e2e tests drive the node through it.
const codexWrapperFixtureDir = "../../agentexec/codex/codexwrapper/testdata/codex_wrappers"

// pnpmShim lays out what `pnpm add -g @openai/codex` leaves: the shim the named pnpm wrote and the codex.js it runs.
func pnpmShim(t *testing.T, dir, name string) (shim, script string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(codexWrapperFixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	rel := regexp.MustCompile(`(\.\./)?global/[^'"]*/node_modules/@openai/codex/bin/codex\.js`).FindString(string(body))
	shim, script = filepath.Join(dir, "codex"), filepath.Join(dir, rel)
	for path, text := range map[string]string{shim: string(body), script: fakeCodexCLI} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return shim, script
}

// With only a pnpm install, the four things that need a Codex the node has checked run the shim's codex.js itself:
// a read-only start, archiving, going on with a thread Persona did not start, and model.run.
func TestPnpmOnlyCodexRunsItsOwnScriptDirectly(t *testing.T) {
	for i, name := range []string{"pnpm-9.sh", "pnpm-10.sh", "pnpm-12.sh"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
			started := fmt.Sprintf("019c1c00-0000-7000-8000-00000000d%d01", i+1)
			outside := fmt.Sprintf("019c1c00-0000-7000-8000-00000000d%d02", i+1)
			home := t.TempDir()
			proj, codexHome := filepath.Join(home, "proj"), filepath.Join(home, ".codex")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			shim, script := pnpmShim(t, filepath.Join(home, ".local", "share", "pnpm"), name)
			path := filepath.Dir(shim) + ":/usr/bin:/bin"
			writeShellRCs(t, home, "export PATH=\""+path+"\"\n")
			t.Setenv("PATH", path)
			runLog := filepath.Join(home, "run.log")
			t.Setenv("FAKE_CODEX_LOG", runLog)
			pnpmTestRollout(t, codexHome, proj, outside)

			fh := startTestFakeHerdr(t, proj, started)
			fh.onStart = func([]string) { pnpmTestRollout(t, codexHome, proj, started) }
			peer, _ := startCodexWrapperNodePeer(t, home)
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			var out map[string]any
			if err := peer.Call(ctx, "node.configure", map[string]any{
				"codex":           map[string]any{"homes": []string{codexHome}, "legacy_home": codexHome, "discovery": false},
				"herdr_autostart": false,
			}, &out); err != nil {
				t.Fatal(err)
			}
			if row := callLaunchersList(t, peer)["codex"]; row.Name != "codex" || row.ReadonlyUnsupported {
				t.Errorf("codex row = %+v, want one that takes read-only", row)
			}
			lastStart := func() []string {
				fh.mu.Lock()
				defer fh.mu.Unlock()
				if len(fh.startArgvs) == 0 {
					return []string{""}
				}
				return slices.Clone(fh.startArgvs[len(fh.startArgvs)-1])
			}

			if err := peer.Call(ctx, "session.start", map[string]any{"cwd": proj, "launcher": "codex", "permission_mode": "plan"}, &out); err != nil {
				t.Errorf("read-only start: %v", err)
			} else if argv := lastStart(); argv[0] != script || !slices.Contains(argv, `sandbox_mode="read-only"`) {
				t.Errorf("read-only start ran %q, want %s with the read-only sandbox", argv, script)
			}

			var ran proto.ModelRunAnswer
			if err := peer.Call(ctx, "model.run", map[string]any{"launcher": "codex", "prompt": "hello", "purpose": "test"}, &ran); err != nil {
				t.Errorf("model.run: %v", err)
			} else if log, _ := os.ReadFile(runLog); !strings.Contains(string(log), "ARGS=") {
				t.Errorf("model.run did not reach the Codex behind the shim: %q", log)
			}

			for _, call := range []string{"session.archive", "session.unarchive"} {
				var done struct{ Native, Via string }
				if err := peer.Call(ctx, call, map[string]any{"session_id": outside}, &done); err != nil || done.Native != "done" || done.Via != "cli" {
					t.Errorf("%s = %+v, %v", call, done, err)
				}
			}

			if err := peer.Call(ctx, "session.start", map[string]any{"resume_session_id": outside, "launcher": "codex"}, &out); err != nil {
				t.Errorf("resume of a thread started elsewhere: %v", err)
			} else if argv := lastStart(); argv[0] != script || !slices.Contains(argv, outside) {
				t.Errorf("resume ran %q, want %s", argv, script)
			}
		})
	}
}

func pnpmTestRollout(t *testing.T, codexHome, cwd, thread string) {
	t.Helper()
	at := time.Now().UTC()
	dir := filepath.Join(codexHome, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Error(err)
		return
	}
	var body []byte
	for _, line := range []map[string]any{
		{"timestamp": at.Format(time.RFC3339Nano), "type": "session_meta",
			"payload": map[string]any{"id": thread, "cwd": cwd, "originator": "codex-tui", "source": "cli", "cli_version": "0.180.0"}},
		{"timestamp": at.Format(time.RFC3339Nano), "type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "hello"}},
	} {
		b, _ := json.Marshal(line)
		body = append(append(body, b...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl"), body, 0o600); err != nil {
		t.Error(err)
	}
}
