package node

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// grantedOfficeProgram is where the office extension's program is in a persona-office skill on this computer.
var grantedOfficeProgram = assistantskills.ProgramFile("office", runtime.GOOS)

// grantedOfficeFiles are the office extension's persona-office skill: its own SKILL.md and its program, no office.sh.
func grantedOfficeFiles() map[string][]byte {
	return map[string][]byte{
		"SKILL.md":           []byte("---\nname: persona-office\ndescription: the office extension's\n---\nRun bin/office.\n"),
		grantedOfficeProgram: []byte("the office program"),
	}
}

// grantedOfficeSkill is the office extension's persona-office as agent.skills.apply sends it, granted the built-in's
// place, with its files.
func grantedOfficeSkill() map[string]any {
	files := grantedOfficeFiles()
	return map[string]any{"name": "persona-office", "plugin": "office", "digest": assistantskills.ProgramSkillDigest(files),
		"files": files, "programs": []string{"office"}, "granted": true}
}

// An Agent Persona starts with a plugin version that holds the office extension's granted persona-office is allowed
// exactly that skill's program without asking, at the path the node wrote it to: the same for the version a start
// reads once and names in --plugin-dir. Before the grant, the default plugin carries no office skill or rule.
func TestAgentAllowsTheGrantedOfficeProgram(t *testing.T) {
	n := agentSkillsNode(t)
	before := n.pluginDir()
	baseTools := compat.MCPAllowedToolNames(assistantwire.AgentOwnTools)
	if got := strings.Split(n.agentAllowedTools(true), ","); !slices.Equal(got, baseTools) {
		t.Fatalf("default plugin without granted office should only allow AgentOwnTools: %q", got)
	}

	need, err := applyAgentSkillsRequest(t, n, map[string]any{"skills": []any{grantedOfficeSkill()}})
	if err != nil {
		t.Fatal(err)
	}
	if len(need) != 0 {
		t.Fatalf("with its files: need %q", need)
	}
	plugin := n.pluginDir()
	if plugin == before || filepath.Dir(plugin) != n.pluginRoot() {
		t.Fatalf("the plugin after the grant is %s (was %s)", plugin, before)
	}
	program := filepath.Join(plugin, "skills", "persona-office", filepath.FromSlash(grantedOfficeProgram))
	if !filepath.IsAbs(program) {
		t.Fatalf("the program's path %s is not absolute", program)
	}
	want := append(slices.Clone(baseTools), "Bash("+program+" *)")
	for _, got := range []string{n.agentAllowedTools(true), n.agentAllowedToolsWith(plugin)} {
		if tools := strings.Split(got, ","); !slices.Equal(tools, want) {
			t.Fatalf("allowed %q\nwant %q", tools, want)
		}
		if strings.Contains(got, "office.sh") {
			t.Fatalf("legacy office.sh rule beside the granted skill: %s", got)
		}
	}
	if _, err := os.Lstat(filepath.Join(plugin, "skills", "persona-office", "scripts", "office.sh")); !os.IsNotExist(err) {
		t.Fatalf("the granted version carries legacy office.sh: %v", err)
	}
	// The version before keeps its own rules (no office program) for sessions that loaded it.
	if got := strings.Split(n.agentAllowedToolsWith(before), ","); !slices.Equal(got, baseTools) {
		t.Fatalf("the prior version: %q", got)
	}
}

// The same persona-office without the grant (or another extension's) never enters the Agents' plugin, and no program
// of the skill runs without asking.
func TestAgentRejectsUngrantedOfficeSkill(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"not granted":       func(s map[string]any) { delete(s, "granted") },
		"another extension": func(s map[string]any) { s["plugin"] = "ext.office" },
	} {
		t.Run(name, func(t *testing.T) {
			n := agentSkillsNode(t)
			before := n.pluginDir()
			skill := grantedOfficeSkill()
			change(skill)
			if need, err := applyAgentSkillsRequest(t, n, map[string]any{"skills": []any{skill}}); err != nil || len(need) != 0 {
				t.Fatalf("apply: need %q, err %v", need, err)
			}
			if got := n.pluginDir(); got != before {
				t.Fatalf("an ungranted persona-office moved the plugin to %s", got)
			}
			want := compat.MCPAllowedToolNames(assistantwire.AgentOwnTools)
			if got := strings.Split(n.agentAllowedTools(true), ","); !slices.Equal(got, want) {
				t.Fatalf("allowed %q\nwant %q", got, want)
			}
		})
	}
}

func applyOfficeGrant(t *testing.T, dir string, granted bool) {
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", dir)
	f := grantedOfficeFiles()
	if need, err := assistantskills.ApplyPlugins(dir, []assistantskills.PluginSkill{{Name: "persona-office", Plugin: "office", Digest: assistantskills.ProgramSkillDigest(f), Files: f, Programs: []string{"office"}, Granted: granted}}); err != nil || len(need) != 0 {
		t.Fatalf("apply persona-office grant (granted=%v): need %v, err %v", granted, need, err)
	}
}

// The assistant whose skills hold the copy of the office extension's granted persona-office (the plugin skills'
// record grants it, Sync copied it in despite a user's persona-office) is allowed that copy's program at its exact
// path. A copy changed on disk loses the rule; once the manager no longer grants it, the next Sync removes the
// granted copy and leaves no persona-office skill or no-ask rule.
func TestAssistantAllowsTheGrantedOfficeProgram(t *testing.T) {
	plugins := t.TempDir()
	n, home := testNode(t)
	skills := filepath.Join(identity.AssistantDir(home), ".claude", "skills")
	program := filepath.Join(skills, "persona-office", filepath.FromSlash(grantedOfficeProgram))
	user := t.TempDir()
	writeFile(t, filepath.Join(user, "persona-office", "SKILL.md"), "---\nname: persona-office\ndescription: mine\n---\n")

	applyOfficeGrant(t, plugins, true)
	if err := assistantskills.Sync(skills, user, assistantskills.Selection{}, t.Logf); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(filepath.Join(skills, "persona-office")); err != nil || !st.IsDir() {
		t.Fatalf("persona-office after Sync is not a copy: %v", err)
	}
	if got := readFileString(t, filepath.Join(skills, "persona-office", "SKILL.md")); got != string(grantedOfficeFiles()["SKILL.md"]) {
		t.Fatalf("the assistant's persona-office is not the granted one: %q", got)
	}
	want := assistantAllowedTools + ",Bash(" + program + " *)"
	if got := n.assistantTools(); got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}

	// The copy changed on disk is no longer the one granted.
	writeFile(t, program, "not the program granted")
	if got := n.assistantTools(); got != assistantAllowedTools {
		t.Fatalf("a changed copy keeps the rule: %s", got)
	}

	// Revoked: the manager sends it without the grant; the next Sync removes the granted copy and issues no rule.
	applyOfficeGrant(t, plugins, false)
	if err := assistantskills.Sync(skills, user, assistantskills.Selection{}, t.Logf); err != nil {
		t.Fatal(err)
	}
	if got := n.assistantTools(); got != assistantAllowedTools {
		t.Fatalf("after the revoke: %s\nwant %s", got, assistantAllowedTools)
	}
	if _, err := os.Lstat(filepath.Join(skills, "persona-office")); !os.IsNotExist(err) {
		t.Fatalf("persona-office stayed after the revoke: %v", err)
	}
}

// readFileString reads p, failing the test when it cannot.
func readFileString(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A running Claude assistant reads its no-ask rules only at start: once they change under it (the built-in's script
// written, a granted skill come or gone), the next idle message resumes it in a fresh process (noAskStale); while
// they stay, it is left running.
func TestAssistantRestartsWhenItsNoAskRulesChange(t *testing.T) {
	// #49357 removed the built-in persona-office; granting its extension skill makes Sync write a real no-ask rule.
	applyOfficeGrant(t, t.TempDir(), true)
	cwd, skills := t.TempDir(), filepath.Join(t.TempDir(), ".claude", "skills")
	p := testProc(agentexec.ProcessStart{Agent: "claude", Cwd: cwd, NoAskSkills: skills, NoAsk: assistantskills.NoAskKey(skills)})
	if p.NoAskStale() {
		t.Fatal("nothing changed, yet stale")
	}
	if err := assistantskills.Sync(skills, t.TempDir(), assistantskills.Selection{}, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if key := assistantskills.NoAskKey(skills); key == "" || !p.NoAskStale() {
		t.Fatalf("granted rules changed NoAskKey but process not stale (key empty=%v)", key == "")
	}
	p = startedLike(p, func(s *procNow) { s.NoAsk = assistantskills.NoAskKey(skills) })
	if p.NoAskStale() {
		t.Fatal("started with the rules of now, yet stale")
	}
	codex := testProc(agentexec.ProcessStart{Agent: "codex", Cwd: cwd, NoAskSkills: skills})
	if codex.NoAskStale() {
		t.Fatal("Codex's app-server is left as it is")
	}
}
