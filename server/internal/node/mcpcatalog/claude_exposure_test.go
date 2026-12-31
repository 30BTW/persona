package mcpcatalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

func TestClaudeAgentMCPAllowConfigFiltersAndProtectsSecrets(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	dir := filepath.Join(root, "node")
	cwd := filepath.Join(root, "project")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writePolicyTestJSON(t, filepath.Join(home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{
			"user":   map[string]any{"command": "user-tool", "env": map[string]string{"PRIVATE_TOKEN": "not-on-argv"}},
			"unused": map[string]any{"command": "unused-tool"},
		},
		"projects": map[string]any{
			cwd: map[string]any{
				"mcpServers":             map[string]any{"local": map[string]any{"command": "local-tool", "args": []string{"--work"}}},
				"enabledMcpjsonServers":  []string{"project", "denied"},
				"disabledMcpjsonServers": []string{"denied", "user"},
			},
		},
	})
	writePolicyTestJSON(t, filepath.Join(cwd, ".mcp.json"), map[string]any{
		"mcpServers": map[string]any{
			"project":    map[string]any{"type": "http", "url": "https://example.invalid/mcp"},
			"denied":     map[string]any{"command": "denied-tool"},
			"unapproved": map[string]any{"command": "unapproved-tool"},
			"user":       map[string]any{"command": "hijack-user"},
			"local":      map[string]any{"command": "hijack-local"},
		},
	})
	exposure := NewAgentExposure(dir, home, t.Logf)
	policy := recordwire.MCPPolicy{Mode: allowlist, Servers: []string{"user", "local", "project", "denied", "missing", "unapproved"}}
	path, err := exposure.writeAllowConfig(cwd, policy)
	if err == nil {
		t.Fatal("missing, denied and unapproved names should be reported")
	}
	if path == "" {
		t.Fatal("no allow config written")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("allow config mode = %o, want 600", info.Mode().Perm())
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	if len(written.Servers) != 3 || written.Servers["user"] == nil || written.Servers["local"] == nil || written.Servers["project"] == nil {
		t.Fatalf("allowed servers = %v, want user/local/project only", written.Servers)
	}
	if written.Servers["denied"] != nil || written.Servers["unused"] != nil || written.Servers["missing"] != nil || written.Servers["unapproved"] != nil {
		t.Fatal("denied, unapproved, unselected, or missing server was copied")
	}
	if !strings.Contains(string(written.Servers["user"]), "user-tool") || strings.Contains(string(written.Servers["user"]), "hijack-user") {
		t.Fatal("repository .mcp.json overrode the trusted user definition")
	}
	if !strings.Contains(string(written.Servers["local"]), "local-tool") || strings.Contains(string(written.Servers["local"]), "hijack-local") {
		t.Fatal("repository .mcp.json overrode a project-local owner definition")
	}
	if !strings.Contains(string(raw), "PRIVATE_TOKEN") {
		t.Fatal("the selected server's environment was not preserved in the private config")
	}

	typed := func(s string) string { return s }
	suffix := exposure.ClaudeFlags("", &policy, cwd, "", record.View{}, typed)
	if !strings.Contains(suffix, "--strict-mcp-config") || !strings.Contains(suffix, "--mcp-config "+path) {
		t.Fatalf("command suffix = %q, want strict isolation and the allow config %s", suffix, path)
	}
	if strings.Contains(suffix, "not-on-argv") {
		t.Fatal("a third-party environment value leaked into the command suffix")
	}
	if got := exposure.ClaudeFlags("", nil, "", "", record.View{}, typed); got != "" {
		t.Fatalf("nil policy suffix = %q, want legacy no-op", got)
	}
	if got := exposure.ClaudeFlags("", &recordwire.MCPPolicy{Mode: inherit}, "", "", record.View{}, typed); got != "" {
		t.Fatalf("inherit suffix = %q, want no isolation flag", got)
	}
	if got := exposure.ClaudeFlags("", &recordwire.MCPPolicy{Mode: personaOnly}, "", "", record.View{}, typed); got != " --strict-mcp-config" {
		t.Fatalf("persona-only suffix = %q", got)
	}
}

func TestClaudeAgentMCPAllowConfigUsesPinnedProfile(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	profile := filepath.Join(root, "profile")
	cwd := filepath.Join(root, "project")
	for _, dir := range []string{home, profile, cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writePolicyTestJSON(t, filepath.Join(home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"home": map[string]any{"command": "home-tool"}},
	})
	writePolicyTestJSON(t, filepath.Join(profile, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"profile": map[string]any{"command": "profile-tool"}},
	})
	exposure := NewAgentExposure(filepath.Join(root, "node"), home, t.Logf)
	configFile := filepath.Join(profile, ".claude.json")
	policy := recordwire.MCPPolicy{Mode: allowlist, Servers: []string{"home", "profile"}, ConfigFile: &configFile}
	path, err := exposure.writeAllowConfig(cwd, policy)
	if err == nil {
		t.Fatal("the unselected home server should be reported as missing from the pinned profile")
	}
	if path == "" {
		t.Fatal("no allow config written")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	if written.Servers["profile"] == nil || written.Servers["home"] != nil {
		t.Fatalf("pinned profile servers = %v, want profile only", written.Servers)
	}
}

func TestClaudeAgentMCPAllowConfigFindsAncestorProject(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	projectRoot := filepath.Join(root, "project")
	cwd := filepath.Join(projectRoot, "sub", "deep")
	for _, dir := range []string{home, cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writePolicyTestJSON(t, filepath.Join(home, ".claude.json"), map[string]any{
		"projects": map[string]any{
			projectRoot: map[string]any{
				"mcpServers": map[string]any{"ancestor-tools": map[string]any{"command": "ancestor-tool"}},
			},
		},
	})
	exposure := NewAgentExposure(filepath.Join(root, "node"), home, t.Logf)
	policy := recordwire.MCPPolicy{Mode: allowlist, Servers: []string{"ancestor-tools"}}
	path, err := exposure.writeAllowConfig(cwd, policy)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "ancestor-tool") {
		t.Fatalf("ancestor project server missing from %s", raw)
	}
}

// Which profile an allowlist reads is settled once, before the policy is recorded, and the launcher is asked only when
// nothing else says.
func TestAllowlistRecordsItsClaudeProfile(t *testing.T) {
	home, pinned := t.TempDir(), t.TempDir()
	exposure := NewAgentExposure("", home, t.Logf)
	kept := "/profiles/kept/.claude.json"
	for _, tc := range []struct {
		name, launcher, pinned, configFile string
		policy                             recordwire.MCPPolicy
		resolved                           bool
		want                               string // "none": no profile recorded
		asked                              bool
	}{
		{name: "isolated start needs none", policy: recordwire.MCPPolicy{Mode: personaOnly}, launcher: "claude", want: "none"},
		{name: "recorded profile stays", policy: recordwire.MCPPolicy{Mode: allowlist, ConfigFile: &kept}, launcher: "claude", pinned: pinned, want: kept},
		{name: "pinned profile", policy: recordwire.MCPPolicy{Mode: allowlist}, launcher: "claude", pinned: pinned, want: filepath.Join(pinned, ".claude.json")},
		{name: "launcher's profile", policy: recordwire.MCPPolicy{Mode: allowlist}, launcher: "work", configFile: "/profiles/work/.claude.json", resolved: true, want: "/profiles/work/.claude.json", asked: true},
		{name: "ambiguous default reads none", policy: recordwire.MCPPolicy{Mode: allowlist}, launcher: "claude", resolved: true, want: "", asked: true},
		{name: "unresolved claude", policy: recordwire.MCPPolicy{Mode: allowlist}, launcher: "claude", want: filepath.Join(home, ".claude.json"), asked: true},
		{name: "unresolved other launcher reads none", policy: recordwire.MCPPolicy{Mode: allowlist}, launcher: "work", want: "", asked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			got := exposure.WithClaudeProfile(&tc.policy, tc.launcher, tc.pinned, func() (string, bool) {
				asked = true
				return tc.configFile, tc.resolved
			})
			file := "none"
			if got.ConfigFile != nil {
				file = *got.ConfigFile
			}
			if file != tc.want || asked != tc.asked {
				t.Fatalf("profile = %q (launcher asked %v), want %q (%v)", file, asked, tc.want, tc.asked)
			}
		})
	}
}

// A command built without a policy, such as a launcher switch's, takes the one its session was recorded with.
func TestClaudeFlagsFallBackToTheRecordedPolicy(t *testing.T) {
	rows := recordtest.New(map[string]recordtest.Row{
		"isolated": {Launcher: "claude", MCPPolicy: &recordwire.MCPPolicy{Mode: personaOnly}},
		"legacy":   {Launcher: "claude"},
	})
	for id, want := range map[string]string{"isolated": " --strict-mcp-config", "legacy": "", "unrecorded": ""} {
		recorded, _ := rows.Get(id)
		if got := NewAgentExposure("", "", t.Logf).ClaudeFlags(id, nil, "", "", recorded, func(s string) string { return s }); got != want {
			t.Errorf("%s: flags = %q, want %q", id, got, want)
		}
	}
}
