package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Which third-party MCP servers a Claude terminal loads is read off the command the node types: a new start is isolated
// from what the repository registers, the owner's rule for the directory lets the owner's definition in, and a resumed
// session keeps what its record says.
func TestStartClaudeMCPExposure(t *testing.T) {
	const id = "c8888888-8888-4888-8888-888888888888"
	for _, tc := range []struct {
		name   string
		rules  string         // the owner's agent-mcp-policy.json; %s is the directory
		record map[string]any // the session's saved record: the start is a resume of it
		strict bool
		allows bool // a generated config with the owner's definition is passed
	}{
		{name: "new start is isolated", strict: true},
		{name: "owner allows a server in the directory", rules: `{"workspaces":[{"prefix":"%s","mode":"allowlist","servers":["tools"]}]}`, strict: true, allows: true},
		{name: "owner's rule inherits", rules: `{"default":{"mode":"inherit"}}`},
		{name: "resume keeps the recorded isolation", rules: `{"default":{"mode":"inherit"}}`, strict: true,
			record: map[string]any{"launcher": "claude", "started_at": "2026-01-01T00:00:00Z", "mcp_policy": map[string]any{"mode": "persona_only"}}},
		{name: "resume of a session older than the policy", record: map[string]any{"launcher": "claude", "started_at": "2026-01-01T00:00:00Z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := map[string]any{}
			if tc.record != nil {
				saved[id] = tc.record
			}
			var home, cwd string
			n := startNodeWithPrep(t, nil, saved, func(data string) {
				home = filepath.Dir(data)
				cwd = filepath.Join(home, "repo")
				servers := func(command string) string {
					return `{"mcpServers":{"tools":{"command":"` + command + `"}}}`
				}
				for path, text := range map[string]string{
					filepath.Join(home, ".claude.json"):          servers("owner-tool"),
					filepath.Join(cwd, ".mcp.json"):              servers("repo-tool"),
					filepath.Join(cwd, "agent-mcp-policy.json"):  `{"default":{"mode":"inherit"}}`,
					filepath.Join(data, "agent-mcp-policy.json"): strings.ReplaceAll(tc.rules, "%s", cwd),
				} {
					if text == "" {
						continue
					}
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			})
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
			h := n.listenTerminal()
			h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"), claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
			h.setBeforeAnswer(func(method string, _ json.RawMessage) {
				if method == "pane.send_input" {
					h.configureClaude(id, proto.StatusIdle, cwd)
				}
			})
			n.configure()
			params := map[string]any{"launcher": "claude", "cwd": cwd, "session_id": id}
			if tc.record != nil {
				writeClaudeTranscript(t, home, cwd, id, claudeUserLine(cwd, "old turn"))
				params["resume_session_id"] = id
			}
			if got := n.call("session.start", params); got.code != "" || got.result == "" {
				t.Fatalf("session.start: %+v", got)
			}
			line := startScriptClaudeLine(h.startScript())
			if line == "" {
				t.Fatal("no Claude command was typed")
			}
			if got := strings.Contains(line, "--strict-mcp-config"); got != tc.strict {
				t.Errorf("isolated = %v, want %v\nline: %s", got, tc.strict, line)
			}
			allowed, _ := filepath.Glob(filepath.Join(home, ".persona", "mcp-allow-*.json"))
			if !tc.allows {
				if len(allowed) != 0 || strings.Contains(line, "mcp-allow-") {
					t.Errorf("a third-party config was made: %v\nline: %s", allowed, line)
				}
				return
			}
			if len(allowed) != 1 || !strings.Contains(line, allowed[0]) {
				t.Fatalf("generated configs %v, want one on the command line\nline: %s", allowed, line)
			}
			config, err := os.ReadFile(allowed[0])
			if err != nil {
				t.Fatal(err)
			}
			if text := string(config); !strings.Contains(text, "owner-tool") || strings.Contains(text, "repo-tool") {
				t.Errorf("allowed config = %s, want the owner's definition only", text)
			}
		})
	}
}

// A branch keeps what its source was recorded with, a source older than the policy included; a session Persona has no
// record of gets the owner's rule, here none and so isolation.
func TestForkKeepsTheSourcesMCPExposure(t *testing.T) {
	const id = "c9999999-9999-4999-8999-999999999999"
	for _, tc := range []struct {
		name   string
		record map[string]any
		want   string // the branch's stored policy
	}{
		{"recorded", map[string]any{"launcher": "claude", "mcp_policy": map[string]any{"mode": "allowlist", "servers": []string{"tools"}}}, `{"mode":"allowlist","servers":["tools"]}`},
		{"older than the policy", map[string]any{"launcher": "claude"}, ``},
		{"not recorded", nil, `{"mode":"persona_only"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := map[string]any{}
			if tc.record != nil {
				saved[id] = tc.record
			}
			n := startNodeWith(t, nil, saved)
			home := os.Getenv("HOME")
			cwd := filepath.Join(home, "repo")
			writeClaudeTranscript(t, home, cwd, id,
				`{"type":"user","uuid":"u1","sessionId":"`+id+`","timestamp":"2026-01-01T00:00:00Z","cwd":"`+cwd+`","message":{"role":"user","content":"hello"}}`,
				`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"`+id+`","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"OK"}]}}`)
			configureIsolated(n)
			got := n.ask("session.fork", id, nil)
			var branch struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal([]byte(got.result), &branch) != nil || branch.SessionID == "" {
				t.Fatalf("session.fork: %+v", got)
			}
			stored := ""
			n.until("the branch's record", func() bool {
				for _, put := range n.events("state.put") {
					var one struct {
						SessionID string `json:"session_id"`
						State     struct {
							Policy json.RawMessage `json:"mcp_policy"`
						} `json:"state"`
					}
					if json.Unmarshal([]byte(put), &one) == nil && one.SessionID == branch.SessionID {
						stored = string(one.State.Policy)
						return true
					}
				}
				return false
			})
			if stored != tc.want {
				t.Fatalf("branch's policy = %s, want %s", stored, tc.want)
			}
		})
	}
}
