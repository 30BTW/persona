package localext

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func contextFixture(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestContextDetailAgy(t *testing.T) {
	home := t.TempDir()
	src := ContextSources{
		Home:         home,
		Profile:      filepath.Join(home, ".gemini", "antigravity-cli"),
		AssistantDir: filepath.Join(home, ".persona", "assistant"),
		MemoryDir:    filepath.Join(home, ".claude", "memory"),
	}
	row := proto.Session{SessionID: "agy-abcd1234", Agent: "agy", Cwd: t.TempDir(), Assistant: true}
	contextFixture(t, src.Home, ".gemini/GEMINI.md", "global rules\nAPI_KEY=hidden\n"+src.Home+"/docs\n"+strings.Repeat("a", 18000))
	contextFixture(t, src.AssistantDir, "AGENTS.md", "assistant")
	contextFixture(t, src.MemoryDir, "MEMORY.md", "index\nsecret: hidden")
	contextFixture(t, src.Profile, "persona-supervision/abcd1234/AGENTS.md", "policy")
	contextFixture(t, row.Cwd, "GEMINI.md", "workspace\n\"env\": {\n\"foo\":\"hidden\"\n}")
	contextFixture(t, src.Profile, "mcp/docs/z.json", "hidden")
	contextFixture(t, src.Profile, "mcp/docs/a.json", "hidden")
	contextFixture(t, src.Profile, "mcp/docs/sk-hidden.json", "hidden")
	contextFixture(t, src.Profile, "builtin/skills/test/SKILL.md", "---\nname: plan\ndescription: >-\n  Workflow\n  notes\n---\nRead me\ntoken: hidden")
	if err := os.Symlink(filepath.Join(src.Home, ".gemini/GEMINI.md"), filepath.Join(row.Cwd, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	d, err := src.Collect(t.Context(), &row)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Rules) != 4 || !d.Rules[0].Truncated || len(d.Rules[0].Preview) > 16<<10 || d.Rules[2].Scope != "supervision" || d.MemoryIndex == nil {
		t.Fatalf("unexpected rules or memory: %d", len(d.Rules))
	}
	if len(d.Skills) != 1 || d.Skills[0].Name != "plan" || d.Skills[0].Description != "Workflow notes" || !strings.Contains(d.Skills[0].Preview, "Read me") || strings.HasPrefix(d.Skills[0].Preview, "---") {
		t.Fatal(d.Skills)
	}
	if len(d.MCPServers) != 1 || !slices.Equal(d.MCPServers[0].Lazy, []string{"a", "z"}) {
		t.Fatal(d.MCPServers)
	}
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "hidden") || strings.Contains(string(b), src.Home) {
		t.Fatal("unsanitized response")
	}
}

func TestContextDetailHomeSymlinksAndDedup(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	src := ContextSources{
		Home:         home,
		Profile:      filepath.Join(home, ".gemini", "antigravity-cli"),
		AssistantDir: filepath.Join(home, ".persona", "assistant"),
	}
	row := proto.Session{SessionID: "agy-sym", Agent: "agy", Cwd: src.AssistantDir, Assistant: true}
	contextFixture(t, home, "config/GEMINI.md", "linked global rules")
	contextFixture(t, home, "packs/my-skill/SKILL.md", "---\nname: my-skill\ndescription: Linked skill\n---\nBody")
	contextFixture(t, src.AssistantDir, ".claude/skills/persona-work/SKILL.md", "---\nname: persona-work\ndescription: Work skill\n---\nBody")
	contextFixture(t, outside, "escape/SKILL.md", "---\nname: escape\ndescription: Outside home\n---\nsecret")
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src.AssistantDir, ".agents", "skills"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "config", "GEMINI.md"), filepath.Join(home, ".gemini", "GEMINI.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "packs", "my-skill"), filepath.Join(home, ".gemini", "skills", "my-skill")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "escape"), filepath.Join(home, ".gemini", "skills", "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src.AssistantDir, ".claude", "skills", "persona-work"), filepath.Join(src.AssistantDir, ".agents", "skills", "persona-work")); err != nil {
		t.Fatal(err)
	}
	d, err := src.Collect(t.Context(), &row)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Rules) != 1 || !strings.Contains(d.Rules[0].Preview, "linked global rules") {
		t.Fatalf("expected symlinked global GEMINI.md, got %+v", d.Rules)
	}
	var names []string
	for _, s := range d.Skills {
		names = append(names, s.Scope+":"+s.Name)
	}
	if !slices.Equal(names, []string{"user:my-skill", "assistant:persona-work"}) {
		t.Fatalf("expected symlinked home skill + deduplicated assistant skill without outside escape, got %v", names)
	}
}

func TestContextDetailRejectsHomeLinksToNonDocuments(t *testing.T) {
	home := t.TempDir()
	profile := filepath.Join(home, ".codex")
	contextFixture(t, home, "private/config.json", "private data")
	for _, name := range []string{"AGENTS.md", "skills/example/SKILL.md", "memory/MEMORY.md"} {
		link := filepath.Join(profile, name)
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "private", "config.json"), link); err != nil {
			t.Fatal(err)
		}
	}
	src := ContextSources{Home: home, Profile: profile, MemoryDir: filepath.Join(profile, "memory")}
	d, err := src.Collect(t.Context(), &proto.Session{Agent: "codex", Assistant: true})
	if err != nil || len(d.Rules) != 0 || len(d.Skills) != 0 || d.MemoryIndex != nil {
		t.Fatal("a link exposed a non-document file")
	}
}

func TestContextDetailProfiles(t *testing.T) {
	home := t.TempDir()
	src := ContextSources{Home: home, Profile: filepath.Join(home, ".codex")}
	row := proto.Session{SessionID: "s", Agent: "codex", Cwd: t.TempDir()}
	contextFixture(t, src.Profile, "config.toml", `[mcp_servers.notes]
enabled_tools = ["write","read"]
disabled_tools = ["write"]
[mcp_servers.notes.env]
PRIVATE="hidden"
[mcp_servers.off]
enabled=false`)
	contextFixture(t, src.Profile, "AGENTS.md", "rules")
	contextFixture(t, row.Cwd, ".agents/skills/docs/SKILL.md", "help")
	d, err := src.Collect(t.Context(), &row)
	if err != nil || len(d.Rules) != 1 || len(d.Skills) != 1 || len(d.MCPServers) != 1 || !d.MCPServers[0].ConfiguredOnly || !slices.Equal(d.MCPServers[0].Eager, []string{"read"}) {
		t.Fatal(d, err)
	}
	row.Agent = "claude"
	contextFixture(t, src.Profile, "CLAUDE.md", "profile rules")
	contextFixture(t, src.Profile, ".claude.json", `{"mcpServers":{"notes":{"tools":["configured"],"env":{"TOKEN":"hidden"}}}}`)
	src.Tools = []string{"mcp__docs__find", "mcp__docs__open", "mcp__docs__find"}
	src.Deferred = []string{"mcp__docs__open"}
	d, err = src.Collect(t.Context(), &row)
	if err != nil || len(d.Rules) != 1 || len(d.MCPServers) != 2 || !slices.Equal(d.MCPServers[0].Eager, []string{"find"}) || !slices.Equal(d.MCPServers[0].Lazy, []string{"open"}) || !slices.Equal(d.MCPServers[1].Eager, []string{"configured"}) {
		t.Fatal(d, err)
	}
}

func TestContextDetailEscapedBudget(t *testing.T) {
	home := t.TempDir()
	src := ContextSources{Home: home, Profile: filepath.Join(home, ".codex")}
	for i := range 130 {
		contextFixture(t, src.Profile, fmt.Sprintf("skills/skill%d/SKILL.md", i), "---\ndescription: '"+strings.Repeat("<", 512)+"'\n---\n"+strings.Repeat("&", 5000))
	}
	d, err := src.Collect(t.Context(), &proto.Session{Agent: "codex"})
	b, _ := json.Marshal(d)
	if err != nil || len(b) > 512<<10 || len(d.Skills) != 128 || !d.Truncated {
		t.Fatalf("response %d skills %d err %v", len(b), len(d.Skills), err)
	}
}

func TestContextDetailPrivacy(t *testing.T) {
	text := "Ordinary instructions\n[notes](/private/example/docs)\nC:\\Users\\example\\notes\nAPI_KEY=hidden\nenv:\n  project: hidden\n  child: hidden\n\n\"apiKey\": \"hidden\"\nBearer hidden\nEXAMPLE_VAR=hidden"
	got := cleanPreview(text)
	if !strings.Contains(got, "Ordinary instructions") || strings.Contains(got, "hidden") || strings.Contains(got, "example") {
		t.Fatal("private preview content")
	}
	rows := []proto.Session{{SessionID: "remote", SourceInstanceID: "remote"}, {SessionID: "old", Status: proto.StatusOffline}, {SessionID: "local"}}
	for _, id := range []string{"remote", "old", "missing", "", "local"} {
		if (ContextSession(rows, id, "remote") != nil) != (id == "local") {
			t.Fatal(id)
		}
	}
}

func TestContextDetailRuntimeInjectionsCodexClaudeAgy(t *testing.T) {
	home := t.TempDir()
	handoffBody := "Switched from agy to codex.\nSummary: continue fixing inspector.\nAPI_KEY=super-secret-value\nSee /Users/example/private/repo"
	handoffTag := `<persona-context kind="context" title="Conversation continuity">` + "\n" + handoffBody + "\n</persona-context>"
	switchTag := `<persona-context kind="engine-switch" title="Engine handoff" from="agy" to="codex" model="gpt-5.4">` + "\nHandoff details\n</persona-context>"

	t.Run("codex rollout item_completed and response_item boilerplate skip", func(t *testing.T) {
		rollout := filepath.Join(home, ".codex", "sessions", "2026", "12", "24", "rollout-1.jsonl")
		lines := []string{
			`{"timestamp":"2026-12-24T01:00:00Z","type":"session_meta","payload":{"id":"t1","cwd":"/tmp"}}`,
			`{"timestamp":"2026-12-24T01:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>cwd=/tmp</environment_context>"}]}}`,
			`{"timestamp":"2026-12-24T01:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":` + mustJSONString(t, handoffTag+"\n\nPlease verify this.") + `}]}}}`,
		}
		contextFixture(t, filepath.Dir(rollout), filepath.Base(rollout), strings.Join(lines, "\n")+"\n")
		src := ContextSources{Home: home, Profile: filepath.Join(home, ".codex"), TranscriptPath: rollout}
		d, err := src.Collect(t.Context(), &proto.Session{SessionID: "codex-1", Agent: "codex", Assistant: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Injections) != 1 {
			t.Fatalf("got %d injections, want 1: %+v", len(d.Injections), d.Injections)
		}
		inj := d.Injections[0]
		if inj.Label != "Conversation continuity" || inj.Kind != "context" || inj.Scope != "runtime" || inj.EstimatedTokens <= 0 {
			t.Fatalf("unexpected injection metadata: %+v", inj)
		}
		if !strings.Contains(inj.Preview, "Summary: continue fixing inspector.") {
			t.Fatalf("expected handoff summary in preview: %q", inj.Preview)
		}
		if strings.Contains(inj.Preview, "super-secret-value") || strings.Contains(inj.Preview, "/Users/example") {
			t.Fatalf("unsanitized secret or path in injection preview: %q", inj.Preview)
		}
		if strings.Contains(inj.Preview, "</persona-context>") || strings.Contains(inj.Preview, "<~/") {
			t.Fatalf("unexpected raw or mangled closing tag in preview: %q", inj.Preview)
		}
	})

	t.Run("codex response_item user message fallback", func(t *testing.T) {
		rollout := filepath.Join(home, ".codex", "sessions", "2026", "12", "24", "rollout-2.jsonl")
		lines := []string{
			`{"timestamp":"2026-12-24T01:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for repo"}]}}`,
			`{"timestamp":"2026-12-24T01:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + mustJSONString(t, switchTag+"\n\nNext step") + `}]}}`,
		}
		contextFixture(t, filepath.Dir(rollout), filepath.Base(rollout), strings.Join(lines, "\n")+"\n")
		src := ContextSources{Home: home, Profile: filepath.Join(home, ".codex"), TranscriptPath: rollout}
		d, err := src.Collect(t.Context(), &proto.Session{SessionID: "codex-2", Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Injections) != 1 || d.Injections[0].Kind != "engine-switch" || d.Injections[0].Description != "agy -> codex · gpt-5.4" {
			t.Fatalf("unexpected response_item injection: %+v", d.Injections)
		}
	})

	t.Run("claude jsonl array content skips meta lines", func(t *testing.T) {
		transcriptFile := filepath.Join(home, ".claude", "projects", "p", "claude-1.jsonl")
		lines := []string{
			`{"type":"user","isMeta":true,"message":{"role":"user","content":"<persona-context>ignored meta</persona-context>"}}`,
			`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"<persona-context>\nLive snapshot line\nTOKEN=secret-tok\n</persona-context>"},{"type":"text","text":` + mustJSONString(t, handoffTag) + `},{"type":"text","text":"Actual question"}]}}`,
		}
		contextFixture(t, filepath.Dir(transcriptFile), filepath.Base(transcriptFile), strings.Join(lines, "\n")+"\n")
		src := ContextSources{Home: home, Profile: filepath.Join(home, ".claude"), TranscriptPath: transcriptFile}
		d, err := src.Collect(t.Context(), &proto.Session{SessionID: "claude-1", Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Injections) != 2 {
			t.Fatalf("got %d claude injections, want 2: %+v", len(d.Injections), d.Injections)
		}
		if d.Injections[0].Kind != "snapshot" || !strings.Contains(d.Injections[0].Preview, "Live snapshot line") || strings.Contains(d.Injections[0].Preview, "secret-tok") {
			t.Fatalf("unexpected snapshot injection: %+v", d.Injections[0])
		}
		if d.Injections[1].Label != "Conversation continuity" || d.Injections[1].Kind != "context" {
			t.Fatalf("unexpected handoff injection: %+v", d.Injections[1])
		}
	})

	t.Run("agy transcript jsonl unwraps USER_REQUEST and context resource labels", func(t *testing.T) {
		agyFile := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv1", "transcript.jsonl")
		content := "<USER_REQUEST>\nContent of persona-context://snapshot.txt:\n<persona-context>\nSnapshot body\n</persona-context>\n" + handoffTag + "\nUser prompt\n</USER_REQUEST>"
		lines := []string{
			`{"step_index":0,"source":"SYSTEM","type":"USER_INPUT","status":"DONE","content":"<persona-context>ignored system</persona-context>"}`,
			`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":` + mustJSONString(t, content) + `}`,
		}
		contextFixture(t, filepath.Dir(agyFile), filepath.Base(agyFile), strings.Join(lines, "\n")+"\n")
		src := ContextSources{Home: home, Profile: filepath.Join(home, ".gemini", "antigravity-cli"), TranscriptPath: agyFile}
		d, err := src.Collect(t.Context(), &proto.Session{SessionID: "agy-conv1", Agent: "agy"})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Injections) != 2 || d.Injections[0].Kind != "snapshot" || d.Injections[1].Label != "Conversation continuity" {
			t.Fatalf("unexpected agy injections: %+v", d.Injections)
		}
	})

	t.Run("bounds count, preview length and total wire budget", func(t *testing.T) {
		var blocks strings.Builder
		for i := range 12 {
			blocks.WriteString(fmt.Sprintf(`<persona-context kind="context" title="Block %d">`+"\n%s\n</persona-context>\n", i, strings.Repeat("x", 20000)))
		}
		rollout := filepath.Join(home, ".codex", "sessions", "2026", "12", "24", "rollout-huge.jsonl")
		line := `{"timestamp":"2026-12-24T01:00:00Z","type":"event_msg","payload":{"type":"user_message","message":` + mustJSONString(t, blocks.String()+"Question") + `}}`
		contextFixture(t, filepath.Dir(rollout), filepath.Base(rollout), line+"\n")
		src := ContextSources{Home: home, Profile: filepath.Join(home, ".codex"), TranscriptPath: rollout}
		d, err := src.Collect(t.Context(), &proto.Session{SessionID: "codex-huge", Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Injections) != maxRuntimeInjections || !d.Truncated {
			t.Fatalf("expected %d injections with Truncated=true, got %d (%v)", maxRuntimeInjections, len(d.Injections), d.Truncated)
		}
		for _, inj := range d.Injections {
			if !inj.Truncated || len(inj.Preview) > runtimeInjectionLimit {
				t.Fatalf("injection preview exceeded bound: len=%d truncated=%v", len(inj.Preview), inj.Truncated)
			}
		}
		raw, _ := json.Marshal(d)
		if len(raw) > proto.ContextDetailLimit-contextDetailHeadroom {
			t.Fatalf("serialized response %d exceeded headroom budget", len(raw))
		}
	})
}

func TestContextDetailPersonaMCPToolsForCodexAssistant(t *testing.T) {
	home := t.TempDir()
	profile := filepath.Join(home, ".codex")
	contextFixture(t, profile, "config.toml", `[mcp_servers.docs]
enabled_tools = ["read"]
`)
	eager, lazy := PersonaMCPTools(assistantwire.MCPToolsReply{
		Folding:  true,
		CodeMode: true,
		Tools: []proto.Tool{
			{Name: "kb_search"},
			{Name: "todo_list", DeferLoading: true},
			{Name: "sk-leaked-secret-tool"},
		},
	})
	src := ContextSources{
		Home:     home,
		Profile:  profile,
		Tools:    eager,
		Deferred: lazy,
	}
	d, err := src.Collect(t.Context(), &proto.Session{SessionID: "codex-asst", Agent: "codex", Assistant: true, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.MCPServers) != 2 {
		t.Fatalf("expected docs + persona MCP servers, got %+v", d.MCPServers)
	}
	docs, persona := d.MCPServers[0], d.MCPServers[1]
	if docs.Name != "docs" || !docs.ConfiguredOnly || !slices.Equal(docs.Eager, []string{"read"}) {
		t.Fatalf("unexpected docs server: %+v", docs)
	}
	if persona.Name != "persona" || persona.ConfiguredOnly {
		t.Fatalf("persona server must be runtime-mounted (configured_only=false): %+v", persona)
	}
	wantEager := []string{"code_exec", "kb_search", "persona_tool_call", "persona_tools_search"}
	if !slices.Equal(persona.Eager, wantEager) || !slices.Equal(persona.Lazy, []string{"todo_list"}) {
		t.Fatalf("persona tools = eager %v lazy %v, want %v / [todo_list]", persona.Eager, persona.Lazy, wantEager)
	}
	if persona.EagerTools != len(wantEager) || persona.LazyTools != 1 || persona.EstimatedTokens <= 0 {
		t.Fatalf("unexpected persona counts/tokens: %+v", persona)
	}

	// Verify DiscoverMCP callback populates mounted persona MCP tools dynamically for Codex assistant sessions.
	var queried assistantwire.MCPToolsQuery
	dynSrc := ContextSources{
		Home:             home,
		Profile:          profile,
		CanonicalSession: "canonical-codex-asst",
		DiscoverMCP: func(_ context.Context, q assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
			queried = q
			return assistantwire.MCPToolsReply{
				Folding: true,
				Tools: []proto.Tool{
					{Name: "kb_search"},
					{Name: "todo_list", DeferLoading: true},
				},
			}, nil
		},
	}
	dynDetail, err := dynSrc.Collect(t.Context(), &proto.Session{SessionID: "codex-asst", Agent: "codex", Assistant: true, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if !queried.Assistant || queried.SessionID.String() != "canonical-codex-asst" || !queried.WithSOTASurface {
		t.Fatalf("unexpected DiscoverMCP query: %+v", queried)
	}
	if len(dynDetail.MCPServers) != 2 || dynDetail.MCPServers[1].Name != "persona" || dynDetail.MCPServers[1].ConfiguredOnly ||
		!slices.Equal(dynDetail.MCPServers[1].Eager, []string{"kb_search", "persona_tool_call", "persona_tools_search"}) ||
		!slices.Equal(dynDetail.MCPServers[1].Lazy, []string{"todo_list"}) {
		t.Fatalf("unexpected dynamic persona MCP listing: %+v", dynDetail.MCPServers)
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
