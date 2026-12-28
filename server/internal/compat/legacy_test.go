package compat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestInstalledServiceAndProbeBytesStayStable(t *testing.T) {
	for _, test := range []struct{ name, got, want string }{
		{"node label", NodeLabel, "com.jarvis.node"},
		{"port probe", PortProbeAgent, "jarvis-ports"},
	} {
		if test.got != test.want {
			t.Fatalf("%s changed: got %q, want %q", test.name, test.got, test.want)
		}
	}
}

func TestExactRuntimeAliasesPreserveCustomNames(t *testing.T) {
	for _, pair := range [][2]string{{"jarvis-dsh-runtime", "persona-dsh-runtime"}, {"jarvis-pi-runtime", "persona-pi-runtime"}, {"jarvis-paseo-runtime", "persona-paseo-runtime"}} {
		if RuntimePackage(pair[0]) != pair[1] || LegacyRuntimePackage(pair[1]) != pair[0] {
			t.Fatal(pair)
		}
	}
	for _, name := range []string{"jarvis-user-package", "persona-custom-package", "custom"} {
		if RuntimePackage(name) != name || LegacyRuntimePackage(name) != name {
			t.Fatal("custom package was rewritten", name)
		}
	}
}
func TestHeaderAliasesAndConflicts(t *testing.T) {
	h := http.Header{"X-Jarvis-Op-Id": {"11111111-2222-4333-8444-555555555555"}}
	if HeaderConflict(h, "X-Persona-Op-Id") {
		t.Fatal("single name conflicted")
	}
	h.Set("X-Persona-Op-Id", h.Get("X-Jarvis-Op-Id"))
	if HeaderConflict(h, "X-Persona-Op-Id") {
		t.Fatal("equal values conflicted")
	}
	h.Set("X-Jarvis-Op-Id", "different")
	if !HeaderConflict(h, "X-Persona-Op-Id") {
		t.Fatal("conflicting receipt accepted")
	}
	DelHeader(h, "X-Persona-Op-Id")
	if h.Get("X-Jarvis-Op-Id") != "" || h.Get("X-Persona-Op-Id") != "" {
		t.Fatal("alias survived sanitization")
	}
}
func TestCleanHeaders(t *testing.T) {
	for _, tc := range []struct {
		current, legacy string
		ok              bool
	}{
		{"", "", true}, {"same", "", true}, {"same", "same", true}, {"", "old", true}, {"new", "old", false},
	} {
		h := http.Header{}
		if tc.current != "" {
			h.Set("X-Persona-Op-Id", tc.current)
		}
		if tc.legacy != "" {
			h.Set("X-Jarvis-Op-Id", tc.legacy)
		}
		if ok := CleanHeaders(h, []string{"X-Persona-Client", "X-Persona-Op-Id"}); ok != tc.ok {
			t.Fatalf("%+v: CleanHeaders = %v", tc, ok)
		}
		if tc.ok && (h.Get("X-Persona-Op-Id") != tc.current || h.Get("X-Jarvis-Op-Id") != "") {
			t.Fatalf("%+v: kept %v", tc, h)
		}
	}
	// The optional source hint never rejects a request: a conflict only loses the attribution.
	for _, tc := range []struct{ current, legacy, want string }{
		{"app", "", "app"}, {"app", "app", "app"}, {"", "app", ""}, {"app", "widget", ""},
	} {
		old := HeaderName("X-Persona-Source")
		h := http.Header{"X-Persona-Source": {tc.current}, old: {tc.legacy}}
		if !CleanHeaders(h, nil) || h.Get("X-Persona-Source") != tc.want || h.Get(old) != "" {
			t.Fatalf("%+v: kept %v", tc, h)
		}
	}
}

func TestOnlyExactContextTagsAreProjected(t *testing.T) {
	in := `<persona-context kind="context">Persona project</persona-context><persona-file path="x"/><persona-contextual>Keep</persona-contextual>`
	expected := `<jarvis-context kind="context">Persona project</jarvis-context><jarvis-file path="x"/><persona-contextual>Keep</persona-contextual>`
	if out := LegacyContextTags(in); out != expected {
		t.Fatal(out)
	}
}
func TestProjectionIsScopedAndPreservesOpaqueValues(t *testing.T) {
	focus := []byte(`{"type":"herdr_focus","source":"persona","id":"persona-circuit","mine":true}`)
	if string(ProjectJSON(focus, false)) != string(focus) {
		t.Fatal("stable focus identity was rewritten")
	}
	raw := []byte(`{"type":"items","large":9007199254740993,"items":[{"text":"<persona-context>fixture</persona-context>","title":"Jarvis project","id":"persona-visor"}]}`)
	var out map[string]any
	d := json.NewDecoder(bytes.NewReader(ProjectJSON(raw, false)))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out["large"] != json.Number("9007199254740993") {
		t.Fatal("opaque number was rounded", out["large"])
	}
	item := out["items"].([]any)[0].(map[string]any)
	if item["text"] != `<jarvis-context>fixture</jarvis-context>` || item["title"] != "Jarvis project" || item["id"] != "persona-visor" {
		t.Fatal(item)
	}
	if string(ProjectJSON(raw, true)) != string(raw) {
		t.Fatal("opt-in peer lost canonical bytes")
	}
}

// A message with a "type" and the canonical boolean key but nothing to rename is left as it is without being decoded:
// the hub asks that of every session row and list it pushes to an older app. A look's id is still renamed whatever the
// spacing around its type.
func TestProjectionSkipsMessagesWithNothingToRename(t *testing.T) {
	row := []byte(`{"type":"sessions","machine_id":"box","sessions":[{"session_id":"s000","started_by_persona":true,"last_text":"plain"}]}`)
	if Projects(row) {
		t.Fatal("a row with nothing to rename projects")
	}
	if allocs := testing.AllocsPerRun(10, func() { Projects(row) }); allocs != 0 {
		t.Fatalf("a row with nothing to rename was decoded: %v allocations", allocs)
	}
	look := []byte(`{"type": "look", "id": "persona-visor"}`)
	var out map[string]string
	if err := json.Unmarshal(ProjectJSON(look, false), &out); err != nil || out["id"] != "jarvis" {
		t.Fatalf("a spaced look was not renamed: %v %v", out, err)
	}
}

func TestMCPRegistrationPolicy(t *testing.T) {
	env := map[string]string{"PERSONA_SESSION_ID": "same", "JARVIS_SESSION_ID": "stale", "PERSONA_GUEST": "", "JARVIS_GUEST": "1"}
	builtin := map[string]any{"command": "fixture", "env": env}
	ext := map[string]any{"command": "other"}
	servers := MCPRegistrationServers(map[string]any{"persona": builtin, MCPServer: builtin, "extension": ext})
	if len(servers) != 2 || !reflect.DeepEqual(servers["extension"], map[string]any{"command": "other"}) || servers[MCPServer] != nil {
		t.Fatal(servers)
	}
	got := servers["persona"].(map[string]any)["env"].(map[string]string)
	if got["PERSONA_SESSION_ID"] != "same" || got["JARVIS_SESSION_ID"] != "same" || got["JARVIS_GUEST"] != "" || got[FoldAliasEnv] != "" || env["JARVIS_SESSION_ID"] != "stale" {
		t.Fatal(got, env)
	}
	if got := MCPAllowedToolNames([]string{"lark_agent_reply", "ask_user"}); !reflect.DeepEqual(got, []string{"mcp__persona__lark_agent_reply", "mcp__persona__ask_user"}) {
		t.Fatal(got)
	}
	if got := MCPToolNames([]string{"ask_user"}); !reflect.DeepEqual(got, []string{"mcp__persona__ask_user", "mcp__jarvis__ask_user"}) {
		t.Fatal(got)
	}
}

func TestLegacyContextTagsPreservesBodiesAndProse(t *testing.T) {
	in := "<persona-context kind=\"quote\" title=\"Persona\" url=\"\" msg=\"m1\">\n正文含 <persona-context> 标签\n</persona-context>\n\n请问 <persona-context> 为什么裸露"
	want := "<jarvis-context kind=\"quote\" title=\"Persona\" url=\"\" msg=\"m1\">\n正文含 <persona-context> 标签\n</jarvis-context>\n\n请问 <persona-context> 为什么裸露"
	if got := LegacyContextTags(in); got != want {
		t.Fatalf("LegacyContextTags = %q, want %q", got, want)
	}
	escaped := "<persona-context kind=\"quote\" title=\"Persona\">\n正文含 &lt;persona-context> 和 &lt;/persona-context>\n</persona-context>\n\n修"
	wantEscaped := "<jarvis-context kind=\"quote\" title=\"Persona\">\n正文含 &lt;persona-context> 和 &lt;/persona-context>\n</jarvis-context>\n\n修"
	if got := LegacyContextTags(escaped); got != wantEscaped {
		t.Fatalf("LegacyContextTags(escaped) = %q, want %q", got, wantEscaped)
	}
}

func TestFindAndStripContextBlocksEdgeCases(t *testing.T) {
	twoOpensOneClose := "<persona-context>\n- 现在：2026-11-27 12:29\n</persona-context>\n\n" +
		"<jarvis-context kind=\"quote\" title=\"Persona\" url=\"\" msg=\"m1\">\n引用含 <jarvis-context> 标签\n</jarvis-context>\n\n修"
	wantAfterSnapshot := "<jarvis-context kind=\"quote\" title=\"Persona\" url=\"\" msg=\"m1\">\n引用含 <jarvis-context> 标签\n</jarvis-context>\n\n修"
	if got := StripSnapshotBlocks(twoOpensOneClose); got != wantAfterSnapshot {
		t.Fatalf("StripSnapshotBlocks(2o1c) = %q, want %q", got, wantAfterSnapshot)
	}
	if got := strings.TrimSpace(StripContextBlocks(wantAfterSnapshot, "", false)); got != "修" {
		t.Fatalf("StripContextBlocks(2o1c) = %q, want %q", got, "修")
	}

	paired := "<jarvis-context kind=\"quote\" title=\"Persona\">\n解释 <persona-context>示例</persona-context> 后半段\n</jarvis-context>\n\n修"
	if got := StripSnapshotBlocks(paired); got != paired {
		t.Fatalf("StripSnapshotBlocks(paired) corrupted quote: %q", got)
	}
	blocks := FindContextBlocks(paired)
	if len(blocks) != 1 || strings.TrimSpace(paired[blocks[0].OpenEnd():blocks[0].CloseAt()]) != "解释 <persona-context>示例</persona-context> 后半段" {
		t.Fatalf("FindContextBlocks(paired) = %+v", blocks)
	}
	if got := strings.TrimSpace(StripContextBlocks(paired, "", false)); got != "修" {
		t.Fatalf("StripContextBlocks(paired) = %q, want %q", got, "修")
	}

	twoBlocks := "<persona-context kind=\"quote\" title=\"A\">\n含 <persona-context> 标签\n</persona-context>\n" +
		"<persona-context kind=\"context\" title=\"B\">\n正常块\n</persona-context>\n\n修"
	blocks = FindContextBlocks(twoBlocks)
	if len(blocks) != 2 {
		t.Fatalf("FindContextBlocks(twoBlocks) count = %d, want 2: %+v", len(blocks), blocks)
	}
	if strings.TrimSpace(twoBlocks[blocks[0].OpenEnd():blocks[0].CloseAt()]) != "含 <persona-context> 标签" {
		t.Fatalf("block 0 body = %q", twoBlocks[blocks[0].OpenEnd():blocks[0].CloseAt()])
	}
	if strings.TrimSpace(twoBlocks[blocks[1].OpenEnd():blocks[1].CloseAt()]) != "正常块" {
		t.Fatalf("block 1 body = %q", twoBlocks[blocks[1].OpenEnd():blocks[1].CloseAt()])
	}
	if got := strings.TrimSpace(StripContextBlocks(twoBlocks, "", false)); got != "修" {
		t.Fatalf("StripContextBlocks(twoBlocks) = %q, want %q", got, "修")
	}

	if got := FindContextBlocks("请修 <persona-context> 的问题"); len(got) != 0 {
		t.Fatalf("expected 0 blocks, got %+v", got)
	}
}

func TestCompatHeaderCaseProjectionBoundsAndMCPHardening(t *testing.T) {
	t.Run("case_insensitive_header_conflict_and_nil_safety", func(t *testing.T) {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("nil http.Header panicked: %v", r)
				}
			}()
			if HeaderConflict(nil, "x-persona-op-id") {
				t.Fatal("nil header reported value or conflict")
			}
			DelHeader(nil, "x-persona-op-id")
		}()

		h := http.Header{
			"X-Persona-Op-Id": {"canon-id"},
			"X-Jarvis-Op-Id":  {"legacy-id"},
		}
		if !HeaderConflict(h, "x-persona-op-id") {
			t.Fatal("HeaderConflict missed conflict when queried with lowercase x-persona-op-id")
		}
		if !HeaderConflict(h, "X-Jarvis-Op-Id") {
			t.Fatal("HeaderConflict missed conflict when queried with X-Jarvis-Op-Id")
		}
		DelHeader(h, "x-persona-op-id")
		if len(h) != 0 {
			t.Fatalf("DelHeader lowercase left entries: %v", h)
		}
	})

	t.Run("project_json_preserves_multi_value_streams_and_decodes_unicode_escapes", func(t *testing.T) {
		ndjson := []byte("{\"target_kind\":\"persona\"}\n{\"id\":\"second-line\"}\n")
		if got := ProjectJSON(ndjson, false); !bytes.Equal(got, ndjson) || Projects(ndjson) {
			t.Fatalf("ProjectJSON truncated multi-value input: %q", got)
		}

		escaped := []byte(`{"target_kind":"\u0070ersona","tool_name":"\u0070ersona_settings","url":"\u0070ersona://pair"}`)
		projected := ProjectJSON(escaped, false)
		var decoded map[string]string
		if err := json.Unmarshal(projected, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["target_kind"] != "persona" || decoded["tool_name"] != "persona_settings" || decoded["url"] != "jarvis://pair" || !Projects(escaped) {
			t.Fatalf("ProjectJSON missed unicode-escaped values: %v", decoded)
		}
	})

	t.Run("mcp_registration_removes_stale_alias_mirrors_json_env", func(t *testing.T) {
		var servers map[string]any
		rawConfig := `{"persona":{"command":"personad","env":{"PERSONA_SESSION_ID":"s1","JARVIS_SESSION_ID":"old"}},"jarvis":{"command":"stale"}}`
		if err := json.Unmarshal([]byte(rawConfig), &servers); err != nil {
			t.Fatal(err)
		}
		MCPRegistrationServers(servers)
		if _, exists := servers[MCPServer]; exists {
			t.Fatalf("MCPRegistrationServers kept stale %s entry: %v", MCPServer, servers)
		}
		envAny := servers["persona"].(map[string]any)["env"].(map[string]any)
		if envAny["JARVIS_SESSION_ID"] != "s1" || envAny["PERSONA_SESSION_ID"] != "s1" {
			t.Fatalf("JSON-decoded env map was not mirrored: %v", envAny)
		}

	})
}

func TestAdminCookieNames(t *testing.T) {
	tlsNames := AdminCookieNames(true)
	if len(tlsNames) != 3 || tlsNames[0] != "__Host-persona_admin" || tlsNames[1] != "persona_admin_tls" || tlsNames[2] == tlsNames[1] || !strings.HasSuffix(tlsNames[2], "_admin_tls") {
		t.Fatalf("unexpected TLS admin cookie names: %v", tlsNames)
	}
	plainNames := AdminCookieNames(false)
	if len(plainNames) != 2 || plainNames[0] != "persona_admin" || plainNames[1] == plainNames[0] || !strings.HasSuffix(plainNames[1], "_admin") {
		t.Fatalf("unexpected plain HTTP admin cookie names: %v", plainNames)
	}
}
