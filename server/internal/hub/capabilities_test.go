package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCapabilityRoutesRelayPersistAndRefreshDiscovery(t *testing.T) {
	h, srv, _ := newBusHub(t)
	store := managerDB(t, h)
	clearAssistantSettings(store)
	t.Cleanup(func() { clearAssistantSettings(store) })
	_ = newAssistantNode(t, h)
	const session = "capabilities-main"
	requireNoError(t, store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: session}))
	const extName = "example_extension_tool"
	const extDescription = "Find a matching record."
	fakeExtOf(h).on(fakeConnectorTools, func(json.RawMessage) (any, error) {
		return map[string]any{"tools": []proto.Tool{{Name: extName, Description: extDescription, InputSchema: json.RawMessage(`{"type":"object"}`)}}}, nil
	})
	fakeExtOf(h).on(fakeConnectorTool, func(raw json.RawMessage) (any, error) {
		var in struct{ Name string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		return map[string]any{"handled": in.Name == extName, "result": proto.TextResult("Invalid arguments", true)}, nil
	})
	a := dialAssistant(t, h, srv.URL, true)
	catalog := func(revision string) assistantwire.MCPToolsReply {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		params, _ := json.Marshal(map[string]any{"session_id": session, "assistant": true, "revision": revision})
		out, handled, err := a.svc.NodeRequest(ctx, "server", assistantwire.NodeMCPTools, params)
		if err != nil || !handled {
			t.Fatalf("mcp.tools: handled = %v, err = %v", handled, err)
		}
		raw, _ := json.Marshal(out)
		var reply assistantwire.MCPToolsReply
		requireNoError(t, json.Unmarshal(raw, &reply))
		return reply
	}
	before := catalog("")
	if before.Revision == "" || !slices.ContainsFunc(before.Tools, func(tool proto.Tool) bool { return tool.Name == "ask_user" && !tool.DeferLoading }) {
		t.Fatal("the default Main catalog must advertise ask_user eagerly")
	}
	const path = assistantwire.CapabilityPinningPath
	if status, body := call(t, h.routes(), http.MethodPut, path, h.cfg.Token, `{"kind":"tool","name":"ask_user","scene":"main","mode":"folded"}`); status != http.StatusOK {
		t.Fatalf("manager PUT returned %d %v", status, body)
	}
	after := catalog(before.Revision)
	if after.Unchanged || after.Revision == before.Revision || !after.Folding ||
		!slices.ContainsFunc(after.Tools, func(tool proto.Tool) bool { return tool.Name == "ask_user" && tool.DeferLoading }) {
		t.Fatal("the running Main conversation did not receive its new loading plan and revision")
	}
	if result := a.svc.Tool(t.Context(), assistant.ToolCall{Name: "resource_status", MachineID: "server", SessionID: session}); result.IsError {
		t.Fatalf("direct Service.Tool: %+v", result)
	}
	args := json.RawMessage(`{"session_id":"` + session + `","name":"` + extName + `","assistant":true,"op_id":"fold-test-1","via":"fold","args":{}}`)
	for range 2 {
		result, handled, err := a.svc.NodeRequest(t.Context(), "server", "mcp.call", args)
		if !handled || err != nil || !result.(proto.ToolResult).IsError {
			t.Fatalf("folded extension call: handled = %v, err = %v, reply = %+v", handled, err, result)
		}
	}
	// The prior Manager's Run drains and flushes as it stops. The new process serves the committed rows and choices.
	restartAssistant(t, h)
	mux := h.routes()
	visibility := `{"tool_visibility":{"roles":{"main":{"denylist":["` + extName + `"]}}}}`
	if status, body := call(t, mux, http.MethodPut, assistantwire.ToolVisibilityRoute, h.cfg.Token, visibility); status != http.StatusOK {
		t.Fatalf("manager visibility PUT returned %d %v", status, body)
	}
	status, body := call(t, mux, http.MethodGet, assistantwire.CapabilityUsagePath+"?window=7d&scene=main&manager="+assistantwire.AssistantID, h.cfg.Token, "")
	if status != http.StatusOK {
		t.Fatalf("manager usage returned %d %v", status, body)
	}
	raw, _ := json.Marshal(body)
	var usage assistantwire.CapabilityUsage
	requireNoError(t, json.Unmarshal(raw, &usage))
	if usage.Totals.CallsTotal != 2 || usage.Totals.CallsDirect != 1 || usage.Totals.CallsFolded != 1 || usage.Totals.CallsError != 1 || usage.Totals.LastUsedAt.IsZero() {
		t.Fatalf("Manager execution totals after restart = %+v", usage.Totals)
	}
	if !slices.ContainsFunc(usage.Items, func(row assistantwire.CapabilityUsageEntry) bool {
		return row.Name == extName && row.Source == "extension" && row.CallsFolded == 1 && row.CallsError == 1 &&
			row.Description == extDescription && row.Visibility == assistantwire.CapabilityVisibilityDisabled && row.EffectiveState == assistantwire.CapabilityStateExcluded
	}) {
		t.Fatal("usage omitted the extension error, description, or updated visibility decision")
	}
	status, body = call(t, mux, http.MethodGet, path, h.cfg.Token, "")
	raw, _ = json.Marshal(body)
	var saved assistantwire.CapabilityPinning
	requireNoError(t, json.Unmarshal(raw, &saved))
	if want := []assistantwire.CapabilityPin{{Kind: assistantwire.CapabilityTool, Name: "ask_user", Scene: "main", Mode: assistantwire.CapabilityFolded}}; status != http.StatusOK || !slices.Equal(saved.Overrides, want) {
		t.Fatalf("Manager pinning after restart returned %d %v", status, body)
	}
}

func TestCapabilityRoutesRequireFullCredentials(t *testing.T) {
	h, _, _ := newBusHub(t)
	connectAssistant(t, h)
	mux := h.routes()
	extensionToken := extTokensOf(t, h).issue("example-extension", "Example", []string{extension.ScopeAssistantAsk})
	status, watch := call(t, mux, http.MethodPost, "/api/v1/auth/tokens", h.cfg.Token, `{"name":"Watch","kind":"watch"}`)
	if status != http.StatusOK {
		t.Fatalf("watch pairing returned %d", status)
	}
	for _, route := range []string{assistantwire.RouteCapabilityInspect, assistantwire.RouteCapabilityUsage, assistantwire.RouteCapabilityPins, assistantwire.RouteSetCapabilityPins,
		assistantwire.RouteCLICapabilities, assistantwire.RouteCapabilityMCPServers, assistantwire.RouteSetCapabilityMCPServer} {
		method, path, _ := strings.Cut(route, " ")
		for _, token := range []string{extensionToken, watch["token"].(string)} {
			if status, _ := call(t, mux, method, path, token, `{"reset_all":true}`); status != http.StatusForbidden {
				t.Errorf("%s returned %d with restricted credentials", route, status)
			}
		}
	}
}

func TestCapabilityInspectRelaysToolAndSkillContent(t *testing.T) {
	h, srv, _ := newBusHub(t)
	store := managerDB(t, h)
	clearAssistantSettings(store)
	t.Cleanup(func() { clearAssistantSettings(store) })
	const nodeID = "inspect-computer"
	const skillText = "---\nname: example\n---\nThe full skill.\n"
	const refText = "Reference text.\n"
	const refPath = "references/help.md"
	m := boardNode(t, h, nodeID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.DeviceSkillInspect {
			return map[string]any{}, nil
		}
		var in assistantwire.SkillInspectRequest
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		if in.Scope != assistantwire.SkillInspectShared || in.Cwd != "/home/example/.persona/assistant" || in.Launcher != "" || in.ConfigDir != "" {
			t.Errorf("node got a non-authoritative skill request: %+v", in)
		}
		files := []assistantwire.SkillInspectFile{
			{Path: "SKILL.md", SizeBytes: int64(len(skillText))},
			{Path: refPath, SizeBytes: int64(len(refText))},
		}
		content := skillText
		if in.File == refPath {
			content = refText
		}
		return assistantwire.SkillInspection{Status: assistantwire.SkillInspectReady, Source: assistantwire.SkillInspectUser,
			Files: files, TotalBytes: int64(len(skillText) + len(refText)), ActiveFile: in.File, Content: content, ContentBytes: int64(len(content))}, nil
	})
	m.mu.Lock()
	m.info.Home = "/home/example"
	m.mu.Unlock()
	requireNoError(t, store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: nodeID}))
	_ = dialAssistant(t, h, srv.URL, false)
	mux := h.routes()
	get := func(query string, wantCode int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, assistantwire.CapabilityInspectPath+query, nil)
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		r.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		r.Header.Set("Accept-Language", "ja")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != wantCode || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("inspection %q returned %d %s with cache policy %q", query, w.Code, w.Body, w.Header().Get("Cache-Control"))
		}
		return w
	}
	var tool assistantwire.CapabilityToolInspection
	requireNoError(t, json.Unmarshal(get("?kind=tool&name=ask_user&scene=all", http.StatusOK).Body.Bytes(), &tool))
	if tool.Kind != assistantwire.CapabilityTool || tool.LoadingScene != "main" || tool.Description == "" || tool.Source != "persona" ||
		tool.Breakdown.TotalBytes <= tool.Breakdown.SchemaBytes || !strings.Contains(tool.InputSchema, "\n  ") {
		t.Fatalf("tool inspection = %+v", tool)
	}
	missing := get("?kind=tool&name=no-such-tool", http.StatusNotFound)
	if !strings.Contains(missing.Body.String(), `"code":"capability_tool_unknown"`) ||
		!strings.Contains(missing.Body.String(), i18n.T(i18n.Lang("ja"), "assistant-capabilities.inspect_tool_not_found")) {
		t.Fatalf("unknown tool response = %s", missing.Body)
	}
	for _, tc := range []struct{ extra, path, content string }{{"", "SKILL.md", skillText}, {"&file=" + refPath, refPath, refText}} {
		query := "?kind=skill&name=example&machine_id=ignored&cwd=/ignored&config_dir=/ignored&launcher=ignored" + tc.extra
		var skill assistantwire.CapabilitySkillInspection
		requireNoError(t, json.Unmarshal(get(query, http.StatusOK).Body.Bytes(), &skill))
		if skill.Kind != assistantwire.CapabilitySkill || skill.Scope != assistantwire.SkillInspectShared || skill.Name != "example" ||
			skill.Status != assistantwire.SkillInspectReady || skill.Source != assistantwire.SkillInspectUser || len(skill.Files) != 2 ||
			skill.TotalBytes != int64(len(skillText)+len(refText)) || skill.ActiveFile != tc.path || skill.Content != tc.content ||
			skill.ContentBytes != int64(len(tc.content)) || skill.Truncated {
			t.Fatalf("skill inspection = %+v", skill)
		}
	}
	offline := get("?kind=skill&name=example&scope=cli&machine_id=offline&launcher=claude", http.StatusOK)
	var skill assistantwire.CapabilitySkillInspection
	requireNoError(t, json.Unmarshal(offline.Body.Bytes(), &skill))
	if skill.Status != assistantwire.SkillInspectOffline || skill.Files == nil || len(skill.Files) != 0 ||
		skill.StatusText != i18n.T(i18n.Lang("ja"), "assistant-capabilities.inspect_skill_offline") {
		t.Fatalf("offline skill = %+v", skill)
	}
	for _, query := range []string{"?kind=other&name=example", "?kind=tool", "?kind=tool&name=ask_user&scene=agent",
		"?kind=skill&name=example&scope=other", "?kind=skill&name=example&file=references%2f%2e%2e%2foutside.md",
		"?kind=skill&name=example&file=%2fSKILL.md", "?kind=skill&name=example&file=references%2fdata%00.md",
		"?kind=skill&name=example&scope=cli&launcher=claude"} {
		get(query, http.StatusBadRequest)
	}
}

func TestCLICapabilityInventoryAndCustomMCPRelay(t *testing.T) {
	h, srv, _ := newBusHub(t)
	store := managerDB(t, h)
	clearAssistantSettings(store)
	t.Cleanup(func() { clearAssistantSettings(store) })
	n := newAssistantNode(t, h)
	n.m.mu.Lock()
	n.m.info.Home = "/home/example"
	n.m.online = true
	n.m.mu.Unlock()
	requireNoError(t, store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server"}))
	fakeExtOf(h).onApp(assistantwire.AppPlugins, assistantwire.PluginsMCPServers, func(json.RawMessage) (any, error) {
		return []proto.AssistantMCPServer{{Plugin: "example-extension", ID: "provided", Command: "example-mcp"}}, nil
	})
	_ = dialAssistant(t, h, srv.URL, true)
	mux := h.routes()
	cli := assistantwire.CLICapabilitiesPath + "?launcher=codex"
	status, body := call(t, mux, http.MethodGet, cli, h.cfg.Token, "")
	if status != http.StatusOK || body["status"] != string(assistantwire.CLICapabilitiesReady) || body["engine"] != "codex" {
		t.Fatalf("online inventory returned %d: %v", status, body)
	}
	if tools, ok := body["tools"].([]any); !ok || len(tools) == 0 || tools[0].(map[string]any)["description"] == "" {
		t.Fatalf("inventory did not return described CLI tools: %v", body)
	}
	if status, body := call(t, mux, http.MethodGet, cli+"&machine_id=offline", h.cfg.Token, ""); status != http.StatusOK || body["status"] != "offline" {
		t.Fatalf("offline inventory returned %d: %v", status, body)
	}
	const path = assistantwire.CapabilityMCPServersPath
	const input = `{"source":"custom","name":"local","transport":"stdio","command":"example-mcp","env":{"EXAMPLE_KEY":"fixture-value"}}`
	if status, _ := call(t, mux, http.MethodPut, path, h.cfg.Token, input); status != http.StatusOK {
		t.Fatalf("custom MCP update returned %d", status)
	}
	status, body = call(t, mux, http.MethodGet, path, h.cfg.Token, "")
	var out assistantwire.ManagedMCPServers
	raw, _ := json.Marshal(body)
	requireNoError(t, json.Unmarshal(raw, &out))
	if status != http.StatusOK || len(out.Servers) != 2 || !out.Servers[0].HasSecrets ||
		out.Servers[1].Source != assistantwire.MCPServerExtension || strings.Contains(string(raw), "fixture-value") {
		t.Fatal("Hub relay did not aggregate the extension and redacted Manager setting")
	}
}
