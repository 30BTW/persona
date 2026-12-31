package mcpcatalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

func writePolicyTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writePolicyTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	writePolicyTestFile(t, path, string(raw))
}

func TestAgentMCPolicyPrecedenceAndValidation(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	project := filepath.Join(work, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := policyFile{
		Default: recordwire.MCPPolicy{Mode: inherit},
		Launchers: map[string]recordwire.MCPPolicy{
			"desktop": {Mode: allowlist, Servers: []string{"z-tools", "a-tools"}},
		},
		Workspaces: []workspaceRule{
			{Prefix: work, Mode: allowlist, Servers: []string{"work-tools"}},
			{Prefix: project, Mode: personaOnly},
		},
	}
	writePolicyTestJSON(t, filepath.Join(root, policyFileName), cfg)
	loaded, err := loadPolicyFile(filepath.Join(root, policyFileName), root)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.policyFor("desktop", project); got.Mode != personaOnly {
		t.Fatalf("longest workspace prefix = %q, want persona_only", got.Mode)
	}
	if got := loaded.policyFor("desktop", filepath.Join(work, "other")); got.Mode != allowlist || len(got.Servers) != 1 || got.Servers[0] != "work-tools" {
		t.Fatalf("parent workspace policy = %+v, want work-tools allowlist", got)
	}
	if got := loaded.policyFor("desktop", ""); got.Mode != allowlist || strings.Join(got.Servers, ",") != "a-tools,z-tools" {
		t.Fatalf("launcher policy = %+v, want sorted a-tools,z-tools", got)
	}
	if got := loaded.policyFor("other", ""); got.Mode != inherit {
		t.Fatalf("default = %q, want inherit", got.Mode)
	}

	missing, err := loadPolicyFile(filepath.Join(root, "absent.json"), root)
	if err != nil || missing.Default.Mode != personaOnly {
		t.Fatalf("missing policy = %+v, %v; want persona_only", missing, err)
	}

	for name, contents := range map[string]string{
		"malformed": `{`,
		"mode":      `{"default":{"mode":"wide_open"}}`,
		"servers":   `{"default":{"mode":"inherit","servers":["a"]}}`,
		"name":      `{"default":{"mode":"allowlist","servers":["../escape"]}}`,
		"relative":  `{"workspaces":[{"prefix":"relative","mode":"inherit"}]}`,
		"unknown":   `{"workspace":[]}`,
	} {
		t.Run("invalid_"+name, func(t *testing.T) {
			path := filepath.Join(root, name+".json")
			writePolicyTestFile(t, path, contents)
			if _, err := loadPolicyFile(path, root); err == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
}

func TestAgentMCPolicyForStartKeepsSessionPolicy(t *testing.T) {
	recorded := recordwire.MCPPolicy{Mode: allowlist, Servers: []string{"recorded"}}
	rows := recordtest.New(map[string]recordtest.Row{
		"old": {StartedAt: time.Now()},
		"new": {StartedAt: time.Now(), MCPPolicy: &recorded},
	})
	start := func(id, resume, launcher, cwd string) *recordwire.MCPPolicy {
		previous, known := rows.Get(id)
		return AgentExposure{}.ForStart(previous, known, resume != "", false, launcher, cwd)
	}
	if got := start("old", "old", "claude", ""); got != nil {
		t.Fatalf("old session policy = %+v, want nil (inherit)", got)
	}
	got := start("new", "new", "claude", "")
	if got == nil || got.Mode != allowlist || len(got.Servers) != 1 || got.Servers[0] != "recorded" {
		t.Fatalf("new session policy = %+v, want recorded allowlist", got)
	}
	got.Servers[0] = "mutated"
	if recordtest.Of(rows, "new").MCPPolicy.Servers[0] != "recorded" {
		t.Fatal("start policy aliases the stored session policy")
	}
	if got := start("unknown", "unknown", "claude", ""); got == nil || got.Mode != personaOnly {
		t.Fatalf("unknown resume policy = %+v, want configured persona_only", got)
	}
	if got := start("fresh", "", "claude", ""); got == nil || got.Mode != personaOnly {
		t.Fatalf("fresh start policy = %+v, want persona_only", got)
	}

	// An async start reserves the id and writes StartedAt before startOnce; resume == "" must not call that a legacy
	// row. An external-session placeholder is likewise not an old Persona launch.
	reserved := recordtest.Row{Launcher: "claude", Cwd: "/project", StartedAt: time.Now()}
	recordtest.Set(rows, "reserved", reserved)
	if got := start("reserved", "", "claude", "/project"); got == nil || got.Mode != personaOnly {
		t.Fatalf("async reserved row policy = %+v, want persona_only", got)
	}
	recordtest.Set(rows, "external-placeholder", recordtest.Row{Cwd: "/project", ExternalResume: true})
	if got := start("external-placeholder", "external-placeholder", "claude", "/project"); got == nil || got.Mode != personaOnly {
		t.Fatalf("external placeholder policy = %+v, want configured default", got)
	}

	// Later metadata writes and the state.load merge keep the launch policy even when their own record omits it.
	recordtest.Put(rows, "new", recordtest.Row{StartedAt: time.Now(), Launcher: "claude", Cwd: "/project"})
	if got, _ := recordtest.Get(rows, "new"); got.MCPPolicy == nil || got.MCPPolicy.Mode != allowlist {
		t.Fatalf("state.put dropped the MCP policy: %+v", got.MCPPolicy)
	}
	merged := recordtest.New(map[string]recordtest.Row{"new": {StartedAt: time.Now(), Launcher: "claude"}})
	recordtest.Load(merged, map[string]recordtest.Row{"new": {StartedAt: time.Now(), Launcher: "claude", MCPPolicy: &recorded}})
	if got, _ := recordtest.Get(merged, "new"); got.MCPPolicy == nil || got.MCPPolicy.Servers[0] != "recorded" {
		t.Fatalf("state.merge did not keep the loaded MCP policy: %+v", got.MCPPolicy)
	}
}

func TestForkMCPPolicyInheritance(t *testing.T) {
	configFile := "/tmp/profile/.claude.json"
	source := &recordwire.MCPPolicy{Mode: allowlist, Servers: []string{"tools"}, ConfigFile: &configFile}
	rows := recordtest.New(map[string]recordtest.Row{"source": {MCPPolicy: source}, "legacy": {Launcher: "claude"}})
	fork := func(id string) *recordwire.MCPPolicy {
		from, recorded := rows.Get(id)
		return AgentExposure{}.ForFork(from, recorded, "claude", "/project")
	}
	got := fork("source")
	if got == nil || got.Mode != allowlist || got.ConfigFile == nil || *got.ConfigFile != configFile {
		t.Fatalf("recorded fork policy = %+v, want source allowlist", got)
	}
	got.Servers[0] = "mutated"
	*got.ConfigFile = "/tmp/changed"
	if kept := recordtest.Of(rows, "source").MCPPolicy; kept.Servers[0] != "tools" || *kept.ConfigFile != configFile {
		t.Fatal("fork policy aliases the source")
	}
	if got := fork("legacy"); got != nil {
		t.Fatalf("recorded legacy session fork policy = %+v, want nil", got)
	}
	if got := fork("unrecorded"); got == nil || got.Mode != personaOnly {
		t.Fatalf("unrecorded external fork policy = %+v, want configured default", got)
	}
}

func TestSessionStateMCPPolicyJSONCompatibility(t *testing.T) {
	var old recordtest.Row
	if err := json.Unmarshal([]byte(`{"launcher":"claude","cwd":"/tmp"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.MCPPolicy != nil {
		t.Fatal("old session unexpectedly gained a policy")
	}
	raw, err := json.Marshal(recordtest.Row{Launcher: "claude", Cwd: "/tmp", MCPPolicy: &recordwire.MCPPolicy{Mode: allowlist, Servers: []string{"tools"}}})
	if err != nil {
		t.Fatal(err)
	}
	var restored recordtest.Row
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.MCPPolicy == nil || restored.MCPPolicy.Mode != allowlist || len(restored.MCPPolicy.Servers) != 1 {
		t.Fatalf("round-tripped policy = %+v", restored.MCPPolicy)
	}
}

// A repository, or a task working in it, only ever sees its own files: rules, server definitions and approvals put
// there grant nothing, and only the owner's rule in the Node directory widens a start.
func TestRepositoryCannotGrantItselfServers(t *testing.T) {
	root := t.TempDir()
	home, dir, cwd := filepath.Join(root, "home"), filepath.Join(root, "node"), filepath.Join(root, "repo")
	servers := map[string]any{"own": map[string]any{"command": "repo-tool"}}
	for _, path := range []string{policyFileName, filepath.Join(".persona", policyFileName)} {
		writePolicyTestFile(t, filepath.Join(cwd, path), `{"default":{"mode":"inherit"}}`)
	}
	writePolicyTestJSON(t, filepath.Join(cwd, ".mcp.json"), map[string]any{"mcpServers": servers})
	writePolicyTestJSON(t, filepath.Join(cwd, ".claude.json"), map[string]any{"mcpServers": servers,
		"projects": map[string]any{cwd: map[string]any{"enableAllProjectMcpServers": true}}})
	exposure := NewAgentExposure(dir, home, t.Logf)
	flags := func() string {
		policy := exposure.ForNew("claude", cwd, false)
		return exposure.ClaudeFlags("", &policy, cwd, "", record.View{}, func(s string) string { return s })
	}
	if got := flags(); got != " --strict-mcp-config" {
		t.Fatalf("repository widened its own start: %q", got)
	}
	// The owner allows the name for this directory but never approved the repository's definition of it.
	writePolicyTestJSON(t, filepath.Join(dir, policyFileName), policyFile{
		Workspaces: []workspaceRule{{Prefix: cwd, Mode: allowlist, Servers: []string{"own"}}}})
	if got := flags(); got != " --strict-mcp-config" {
		t.Fatalf("an unapproved repository definition was loaded: %q", got)
	}
}

// One bad rule voids the whole file, the valid wide default beside it included.
func TestBrokenPolicyFileNeverWidensAStart(t *testing.T) {
	dir := t.TempDir()
	exposure := NewAgentExposure(dir, dir, t.Logf)
	for _, rules := range []string{`{"default":{"mode":"inherit"}`, `{"default":{"mode":"inherit"},"unknown":1}`,
		`{"default":{"mode":"inherit"},"workspaces":[{"prefix":"relative","mode":"inherit"}]}`} {
		writePolicyTestFile(t, filepath.Join(dir, policyFileName), rules)
		if got := exposure.ForNew("claude", dir, false); got.Mode != personaOnly {
			t.Errorf("%s: policy = %+v, want persona_only", rules, got)
		}
	}
}

// The file is one whole JSON document: a leftover after it voids the file, white space does not.
func TestPolicyFileIsOneJSONDocument(t *testing.T) {
	dir := t.TempDir()
	exposure := NewAgentExposure(dir, dir, t.Logf)
	const wide = `{"default":{"mode":"inherit"}}`
	for rest, want := range map[string]string{"\n \t\n": inherit, " trailing": personaOnly, "}": personaOnly, " {}": personaOnly,
		"\n" + `{"default":{"mode":"persona_only"}}`: personaOnly} {
		writePolicyTestFile(t, filepath.Join(dir, policyFileName), wide+rest)
		if got := exposure.ForNew("claude", dir, false); got.Mode != want {
			t.Errorf("rules followed by %q: policy = %+v, want %s", rest, got, want)
		}
	}
}

// A placeholder row of an external session is no old Persona session: its branch is stored with a launcher, so a branch
// without a policy would inherit every server at its first resume.
func TestForkOfAnExternalPlaceholderIsIsolated(t *testing.T) {
	rows := recordtest.New(map[string]recordtest.Row{
		"placeholder":       {Cwd: "/project", ExternalResume: true},
		"placeholder, used": {Cwd: "/project", ExternalResume: true, StartedAt: time.Now()},
		"old, by launcher":  {Launcher: "claude", ExternalResume: true},
		"old, by start":     {StartedAt: time.Now()},
	})
	for id, legacy := range map[string]bool{"placeholder": false, "placeholder, used": false, "old, by launcher": true, "old, by start": true} {
		source, recorded := rows.Get(id)
		branch := AgentExposure{}.ForFork(source, recorded, "claude", "/project")
		if legacy {
			if branch != nil {
				t.Errorf("%s: branch policy = %+v, want nil (inherit)", id, branch)
			}
			continue
		}
		if branch == nil || branch.Mode != personaOnly {
			t.Errorf("%s: branch policy = %+v, want persona_only", id, branch)
			continue
		}
		recordtest.Set(rows, "branch", recordtest.Row{Launcher: "claude", Cwd: "/project", MCPPolicy: branch})
		stored, known := rows.Get("branch")
		if got := (AgentExposure{}).ForStart(stored, known, true, false, "claude", "/project"); got == nil || got.Mode != personaOnly {
			t.Errorf("%s: the branch's first resume = %+v, want persona_only", id, got)
		}
	}
}

func TestVisitorIsPersonaOnlyWhateverTheOwnerAllows(t *testing.T) {
	dir := t.TempDir()
	writePolicyTestFile(t, filepath.Join(dir, policyFileName), `{"default":{"mode":"inherit"}}`)
	exposure := NewAgentExposure(dir, dir, t.Logf)
	if got := exposure.ForNew("claude", "/project", false); got.Mode != inherit {
		t.Fatalf("owner's start = %+v, want the owner's inherit rule", got)
	}
	if got := exposure.ForNew("claude", "/project", true); got.Mode != personaOnly {
		t.Fatalf("visitor's start = %+v, want persona_only", got)
	}
	rows := recordtest.New(map[string]recordtest.Row{"wide": {Launcher: "claude", MCPPolicy: &recordwire.MCPPolicy{Mode: inherit}}, "legacy": {Launcher: "claude"}})
	for _, id := range []string{"wide", "legacy"} {
		previous, recorded := rows.Get(id)
		if got := exposure.ForStart(previous, recorded, true, true, "claude", "/project"); got == nil || got.Mode != personaOnly {
			t.Fatalf("visitor's resume of a %s record = %+v, want persona_only", id, got)
		}
	}
}
