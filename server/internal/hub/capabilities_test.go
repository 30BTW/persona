package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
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
	for _, route := range []string{assistantwire.RouteCapabilityUsage, assistantwire.RouteCapabilityPins, assistantwire.RouteSetCapabilityPins,
		assistantwire.RouteCLICapabilities, assistantwire.RouteCapabilityMCPServers, assistantwire.RouteSetCapabilityMCPServer} {
		method, path, _ := strings.Cut(route, " ")
		for _, token := range []string{extensionToken, watch["token"].(string)} {
			if status, _ := call(t, mux, method, path, token, `{"reset_all":true}`); status != http.StatusForbidden {
				t.Errorf("%s returned %d with restricted credentials", route, status)
			}
		}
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
