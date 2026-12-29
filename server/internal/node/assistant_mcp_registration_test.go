//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/testkit"
)

// Exercise the actual launch boundary, including guest restrictions. The fake runtimes never call a model or read a real home.
func TestAssistantMCPRegistrationAtStart(t *testing.T) {
	testkit.Slow(t, "starts real assistant processes for each case (about 11 s)")
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	for _, runtime := range []string{"cli", "guest", "windows-cli", "windows-guest"} {
		for _, resume := range []bool{false, true} {
			t.Run(runtime+"/"+map[bool]string{true: "resume", false: "start"}[resume], func(t *testing.T) {
				f := cliTest(t)
				assistantMCPTestCache(t)
				engine := strings.TrimPrefix(runtime, "windows-")
				fileConfig := engine != runtime
				if fileConfig {
					windowsAssistantMCPTest(t)
				}
				n := f.n

				const id = "11111111-2222-3333-4444-555555555555"
				cwd := filepath.Join(n.home, ".persona", "assistant")
				if err := n.syncAssistantSkills(cwd); err != nil {
					t.Fatal(err)
				}
				if engine == "guest" {
					// A guest runs in a guest's directory, never the owner's assistant workspace (checkGuestCwd, #24466).
					cwd = filepath.Join(n.home, ".persona", "guest", "lark")
					if err := os.MkdirAll(cwd, 0o700); err != nil {
						t.Fatal(err)
					}
					n.state.put(id, sessionState{Guest: []string{"lark_agent_reply"}, Cwd: cwd})
				}
				p, err := n.spawnClaude(id, cwd, "claude", resume, false)
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-p.ready:
				case <-p.exited:
					t.Fatal("fake runtime exited before initialization")
				case <-time.After(5 * time.Second):
					t.Fatal("fake runtime did not initialize")
				}

				var servers map[string]any
				var allowed, builtin []string
				flags := p.cmd.Args
				var config struct {
					Servers map[string]any `json:"mcpServers"`
				}
				raw := []byte(mcpFlag(t, flags, "--mcp-config"))
				if fileConfig {
					path := string(raw)
					if !filepath.IsAbs(path) || strings.Contains(path, `\`) {
						t.Fatalf("not an absolute slash path: %q", path)
					}
					var err error
					raw, err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := json.Unmarshal(raw, &config); err != nil {
					t.Fatal(err)
				}
				servers, allowed = config.Servers, strings.Split(mcpFlag(t, flags, "--allowedTools"), ",")
				if engine != "guest" {
					builtin = strings.Split(mcpFlag(t, flags, "--tools"), ",")
				}
				sessionFlag := "--session-id"
				if resume {
					sessionFlag = "--resume"
				}
				if mcpFlag(t, flags, sessionFlag) != id {
					t.Fatalf("wrong session flag: %v", flags)
				}
				if engine == "guest" && (mcpFlag(t, flags, "--tools") != "" || !slices.Contains(flags, "--strict-mcp-config")) {
					t.Fatalf("guest restrictions lost: %v", flags)
				}
				if len(servers) != 1 || servers["persona"] == nil || servers[compat.MCPServer] != nil {
					t.Fatal(servers)
				}
				// Since #19442, the Office no-ask rule requires a node-written copy, so the setup syncs skills as prepare does.
				if engine == "guest" {
					if want := compat.MCPAllowedToolNames([]string{"lark_agent_reply"}); !slices.Equal(allowed, want) {
						t.Fatalf("guest allowed %v, want %v", allowed, want)
					}
				} else if !slices.Contains(allowed, "mcp__persona") || slices.Contains(allowed, "mcp__"+compat.MCPServer) || !slices.Contains(allowed, noAskRule(filepath.Join(n.assistantSkillsDir(), "persona-office", "scripts", "office.sh"))) {
					t.Fatalf("allowed = %v", allowed)
				}
				wantBuiltin := []string{"Bash", "Read", "Write", "Edit", "Monitor", "Skill", "Agent", "ListAgents", "SendMessage", "TaskStop", "WebFetch", "WebSearch", "ToolSearch"}
				if engine != "guest" && !slices.Equal(builtin, wantBuiltin) {
					t.Fatalf("built-in tools = %v, want %v", builtin, wantBuiltin)
				}
			})
		}
	}
}

func TestAssistantCodexThreadConfig(t *testing.T) {
	n := codexTestNode(t)
	n.bin = "/example/path with spaces/personad"
	for _, tc := range []struct {
		name    string
		compact bool
	}{
		{name: "default"},
		{name: "compact", compact: true},
	} {
		for _, method := range []string{"thread/start", "thread/resume"} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {

				proc, conn, fake := newFakeCodex(t, n, t.TempDir())

				fake.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
				var opts codexThreadOptions
				if tc.compact {
					opts = codexThreadOptions{compactLimit: 400000, compactPrompt: "Retain \"details\".\nNext steps."}
				}
				if err := conn.start(t.Context(), testThread, proc.cwd, method == "thread/resume", opts); err != nil {
					t.Fatal(err)
				}
				var got struct{ Config map[string]any }
				if err := json.Unmarshal(fake.sent(method)[0].Params, &got); err != nil {
					t.Fatal(err)
				}
				want := map[string]any{"shell_environment_policy.inherit": "all", "shell_environment_policy.ignore_default_excludes": true}
				if tc.compact {
					want["model_auto_compact_token_limit"] = float64(opts.compactLimit)
					want["compact_prompt"] = opts.compactPrompt
				}
				prefix := "mcp_servers.persona."
				want[prefix+"command"] = n.bin
				want[prefix+"args"] = []any{"mcp"}
				want[prefix+"env"] = map[string]any{"PERSONA_ASSISTANT": "1", "PERSONA_HOME": n.dir, "PERSONA_SESSION_ID": conn.key}
				want[prefix+"tool_timeout_sec"] = float64(86400)
				want[prefix+"startup_timeout_sec"] = float64(60)
				if !reflect.DeepEqual(got.Config, want) {
					t.Fatalf("%s config = %#v, want %#v", method, got.Config, want)
				}
			})
		}
	}
}
