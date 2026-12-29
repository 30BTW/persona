//go:build !windows

package planstarttest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

type claudeHooksJSON struct {
	Hooks map[string][]struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Type      string   `json:"type"`
			Command   string   `json:"command"`
			Args      []string `json:"args"`
			Timeout   int      `json:"timeout"`
			OnFailure string   `json:"onFailure"`
		} `json:"hooks"`
	} `json:"hooks"`
}

func readHooksJSON(t *testing.T, path string) claudeHooksJSON {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc claudeHooksJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return doc
}

func TestClaudePluginHooksVersionSplitAndEndToEndProtocol(t *testing.T) {
	t.Run("2.1.150 uses native command+args plugin and preserves settings shell and readonly block", func(t *testing.T) {
		var permCalls atomic.Int32
		var allowNext atomic.Bool
		allowNext.Store(true)
		h := newPlanTestHarnessWithHub(t, "2.1.150", "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == "interaction.create" {
				permCalls.Add(1)
				allow := allowNext.Load()
				return proto.Resolution{Allow: &allow, Message: "hub decision"}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		cwd := filepath.Join(h.home, "project")
		sid := "11111111-1111-4111-8111-111111111150"
		h.call(t, "session.start", map[string]any{
			"session_id":       sid,
			"cwd":              cwd,
			"launcher":         "claude",
			"permission_mode":  "plan",
			"enforce_readonly": true,
		})

		cmd := h.herdr.firstTypedCommand()
		nativePlugin := filepath.Join(h.dir, "claude-hooks")
		readonlyPlugin := filepath.Join(nativePlugin, "readonly")
		if !strings.Contains(cmd, "--plugin-dir "+nativePlugin) && !strings.Contains(cmd, "--plugin-dir '"+nativePlugin+"'") {
			t.Fatalf("2.1.150 start must load native hooks plugin %q, got: %s", nativePlugin, cmd)
		}
		if !strings.Contains(cmd, "--plugin-dir "+readonlyPlugin) && !strings.Contains(cmd, "--plugin-dir '"+readonlyPlugin+"'") {
			t.Fatalf("2.1.150 readonly start must load native readonly plugin %q, got: %s", readonlyPlugin, cmd)
		}

		// Settings file stays shell-wrapped without args.
		settingsDoc := readHooksJSON(t, filepath.Join(h.dir, "claude-settings.json"))
		for event, blocks := range settingsDoc.Hooks {
			for _, b := range blocks {
				for _, hk := range b.Hooks {
					if len(hk.Args) != 0 {
						t.Fatalf("settings %s unexpectedly has args: %+v", event, hk)
					}
					if !strings.Contains(hk.Command, "PERSONA_HOME=") {
						t.Fatalf("settings %s missing shell PERSONA_HOME prefix: %q", event, hk.Command)
					}
				}
			}
		}

		// Native plugin uses direct command+args with --persona-home on every event.
		pluginDoc := readHooksJSON(t, filepath.Join(nativePlugin, "hooks", "hooks.json"))
		if len(pluginDoc.Hooks) == 0 {
			t.Fatal("native plugin hooks.json is empty")
		}
		var permArgs []string
		for event, blocks := range pluginDoc.Hooks {
			wantArgs := []string{"hook", nodeclient.HomeFlag, h.dir}
			if event == "PermissionRequest" {
				wantArgs = append(wantArgs, nodeclient.ResultContextFlag)
			}
			for _, b := range blocks {
				for _, hk := range b.Hooks {
					if !slices.Equal(hk.Args, wantArgs) {
						t.Fatalf("native plugin %s args = %v, want %v", event, hk.Args, wantArgs)
					}
					if strings.Contains(hk.Command, "PERSONA_HOME=") || strings.Contains(hk.Command, " hook") {
						t.Fatalf("native plugin %s command leaked shell wrapper: %q", event, hk.Command)
					}
					if event == "PermissionRequest" {
						permArgs = hk.Args
					}
				}
			}
		}

		// Readonly plugin uses native command+args and preserves matcher="*" and onFailure="block".
		roDoc := readHooksJSON(t, filepath.Join(readonlyPlugin, "hooks", "hooks.json"))
		roBlocks := roDoc.Hooks["PreToolUse"]
		if len(roBlocks) != 1 || roBlocks[0].Matcher != "*" || len(roBlocks[0].Hooks) != 1 {
			t.Fatalf("unexpected readonly plugin PreToolUse: %+v", roBlocks)
		}
		roHook := roBlocks[0].Hooks[0]
		wantROArgs := []string{"hook", nodeclient.HomeFlag, h.dir, nodeclient.DispatchReadonlyFlag}
		if roHook.OnFailure != "block" || roHook.Timeout != 86400 || !slices.Equal(roHook.Args, wantROArgs) {
			t.Fatalf("native readonly hook mismatch: %+v", roHook)
		}

		// Expose the test harness's live node.sock inside h.dir (matching production layout) so
		// RunHook reaches the live node strictly via the generated --persona-home h.dir arg.
		if err := os.Symlink(filepath.Join(h.sockDir, "node.sock"), filepath.Join(h.dir, "node.sock")); err != nil {
			t.Fatalf("symlink node.sock into h.dir: %v", err)
		}

		// Execute RunHook directly with the generated native args (clearing PERSONA_HOME first)
		// to verify allow, deny, and approval semantics work end-to-end via --persona-home.
		t.Setenv("PERSONA_HOME", "")

		// 1. Readonly allow: Read passes with empty stdout (allowed).
		var allowOut bytes.Buffer
		readIn := `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","tool_name":"Read","tool_input":{"file_path":"README.md"},"cwd":` + mustJSON(t, cwd) + `}`
		nodeclient.RunHook(context.Background(), roHook.Args[1:], strings.NewReader(readIn), &allowOut)
		if strings.TrimSpace(allowOut.String()) != "" {
			t.Fatalf("readonly Read via native args unexpectedly printed: %s", allowOut.String())
		}

		// 2. Readonly deny: Write is denied with permissionDecision="deny".
		t.Setenv("PERSONA_HOME", "")
		var denyOut bytes.Buffer
		writeIn := `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","tool_name":"Write","tool_input":{"file_path":"x.txt","content":"hi"},"cwd":` + mustJSON(t, cwd) + `}`
		nodeclient.RunHook(context.Background(), roHook.Args[1:], strings.NewReader(writeIn), &denyOut)
		var denyResp struct {
			HookSpecificOutput struct {
				PermissionDecision string `json:"permissionDecision"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(denyOut.Bytes(), &denyResp); err != nil || denyResp.HookSpecificOutput.PermissionDecision != "deny" {
			t.Fatalf("readonly Write via native args = %q (%v), want permissionDecision=deny", denyOut.String(), err)
		}

		// 3. Approval (allow & deny): PermissionRequest via native args with --result-context reaches hub.
		t.Setenv("PERSONA_HOME", "")
		var approveOut bytes.Buffer
		permIn := `{"hook_event_name":"PermissionRequest","session_id":"` + sid + `","permission_mode":"default","tool_name":"Bash","tool_input":{"command":"git commit -m test"},"cwd":` + mustJSON(t, cwd) + `}`
		nodeclient.RunHook(context.Background(), permArgs[1:], strings.NewReader(permIn), &approveOut)
		if permCalls.Load() != 1 || !strings.Contains(approveOut.String(), `"behavior":"allow"`) {
			t.Fatalf("PermissionRequest allow via native args calls=%d out=%q", permCalls.Load(), approveOut.String())
		}

		allowNext.Store(false)
		t.Setenv("PERSONA_HOME", "")
		var rejectOut bytes.Buffer
		nodeclient.RunHook(context.Background(), permArgs[1:], strings.NewReader(permIn), &rejectOut)
		if permCalls.Load() != 2 || !strings.Contains(rejectOut.String(), `"behavior":"deny"`) {
			t.Fatalf("PermissionRequest deny via native args calls=%d out=%q", permCalls.Load(), rejectOut.String())
		}
	})

	t.Run("2.1.149 falls back to shell plugin and shell readonly plugin", func(t *testing.T) {
		h := newPlanTestHarness(t, "2.1.149", "")
		cwd := filepath.Join(h.home, "project")
		sid := "11111111-1111-4111-8111-111111111149"
		h.call(t, "session.start", map[string]any{
			"session_id":       sid,
			"cwd":              cwd,
			"launcher":         "claude",
			"permission_mode":  "plan",
			"enforce_readonly": true,
		})

		cmd := h.herdr.firstTypedCommand()
		shellPlugin := filepath.Join(h.dir, "claude-hooks", "shell")
		shellReadonly := filepath.Join(shellPlugin, "readonly")
		if !strings.Contains(cmd, "--plugin-dir "+shellPlugin) && !strings.Contains(cmd, "--plugin-dir '"+shellPlugin+"'") {
			t.Fatalf("2.1.149 start must fall back to shell plugin %q, got: %s", shellPlugin, cmd)
		}
		if !strings.Contains(cmd, "--plugin-dir "+shellReadonly) && !strings.Contains(cmd, "--plugin-dir '"+shellReadonly+"'") {
			t.Fatalf("2.1.149 readonly start must use shell readonly plugin %q, got: %s", shellReadonly, cmd)
		}

		shellDoc := readHooksJSON(t, filepath.Join(shellPlugin, "hooks", "hooks.json"))
		if len(shellDoc.Hooks) == 0 {
			t.Fatal("2.1.149 shell plugin hooks.json is empty")
		}
		for event, blocks := range shellDoc.Hooks {
			for _, b := range blocks {
				for _, hk := range b.Hooks {
					if len(hk.Args) != 0 || !strings.Contains(hk.Command, "PERSONA_HOME=") {
						t.Fatalf("2.1.149 shell plugin %s must stay shell form: %+v", event, hk)
					}
				}
			}
		}

		roDoc := readHooksJSON(t, filepath.Join(shellReadonly, "hooks", "hooks.json"))
		roHook := roDoc.Hooks["PreToolUse"][0].Hooks[0]
		if roDoc.Hooks["PreToolUse"][0].Matcher != "*" || roHook.OnFailure != "block" || len(roHook.Args) != 0 || !strings.Contains(roHook.Command, nodeclient.DispatchReadonlyFlag) {
			t.Fatalf("2.1.149 shell readonly hook mismatch: %+v", roDoc.Hooks["PreToolUse"][0])
		}
	})

	t.Run("unparseable version falls back to shell settings without plugin", func(t *testing.T) {
		h := newPlanTestHarness(t, "not-a-semver", "")
		cwd := filepath.Join(h.home, "project")
		sid := "11111111-1111-4111-8111-111111111100"
		h.call(t, "session.start", map[string]any{
			"session_id":       sid,
			"cwd":              cwd,
			"launcher":         "claude",
			"permission_mode":  "plan",
			"enforce_readonly": true,
		})

		cmd := h.herdr.firstTypedCommand()
		if strings.Contains(cmd, "--plugin-dir") {
			t.Fatalf("unparseable Claude version must not pass --plugin-dir, got: %s", cmd)
		}
		if !strings.Contains(cmd, "--settings") {
			t.Fatalf("unparseable Claude version must fall back to --settings, got: %s", cmd)
		}
		// Readonly settings file generated under launcher-settings must stay shell-form with onFailure=block.
		matches, err := filepath.Glob(filepath.Join(h.dir, "launcher-settings", "readonly-*.json"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("expected 1 readonly settings file, got %v (%v)", matches, err)
		}
		roDoc := readHooksJSON(t, matches[0])
		pre := roDoc.Hooks["PreToolUse"]
		last := pre[len(pre)-1]
		if last.Matcher != "*" || len(last.Hooks) != 1 || last.Hooks[0].OnFailure != "block" || len(last.Hooks[0].Args) != 0 {
			t.Fatalf("settings fallback readonly hook corrupted: %+v", last)
		}
	})
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
