package mcpserver

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestAgentSessionExposesReportToSupervisorDirectlyAndViaFoldSearch(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	// Exercise mcp.call. An inherited thread or pane routes reports through the durable cli.call queue.
	t.Setenv("CODEX_THREAD_ID", "")
	for _, key := range []string{
		nodeclient.HerdrPaneEnv, nodeclient.HerdrCorePaneEnv, nodeclient.OrcaPaneEnv,
		nodeclient.OrcaLegacyPaneEnv, nodeclient.TernPaneEnv, nodeclient.RexPaneEnv,
	} {
		t.Setenv(key, "")
	}

	reportSchema := json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"},"text":{"type":"string"},"findings":{"type":"array"}},"required":["kind","text"]}`)
	agentTools := []foldNodeTool{
		{Name: "report_to_supervisor", Description: "Report progress or completion to the supervising conversation.", InputSchema: reportSchema},
		{Name: "todo_decisions", Description: "Read task decisions.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: "todo_repositories_get", Description: "Read linked task repositories.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true},
	}

	t.Run("agent_lists_report_to_supervisor_with_always_load_and_finds_and_calls_via_fold", func(t *testing.T) {
		t.Setenv("PERSONA_ASSISTANT", "0")
		rec := installFoldRecorder(t, foldReplyBody(t, "r-agent-ro", true, agentTools), []byte(`{"content":[{"type":"text","text":"reported"}]}`))

		// 1. Direct tools/list exposes report_to_supervisor with anthropic/alwaysLoad while non-reporting agent tools keep no _meta.
		listRes, rerr := handle(context.Background(), "test", listRequest())
		if rerr != nil {
			t.Fatalf("tools/list: %+v", rerr)
		}
		listed := listRes.(map[string]any)["tools"].([]map[string]any)
		var sawReport, sawDecisions bool
		for _, tool := range listed {
			name, _ := tool["name"].(string)
			switch name {
			case "report_to_supervisor":
				sawReport = true
				meta, ok := tool["_meta"].(map[string]any)
				if !ok || meta["anthropic/alwaysLoad"] != true {
					t.Fatalf("report_to_supervisor lacks anthropic/alwaysLoad metadata: %+v", tool)
				}
			case "todo_decisions":
				sawDecisions = true
				if _, present := tool["_meta"]; present {
					t.Fatalf("ordinary agent tool todo_decisions unexpectedly carries metadata: %+v", tool)
				}
			}
		}
		if !sawReport || !sawDecisions {
			t.Fatalf("expected report_to_supervisor and todo_decisions in agent tools/list, got %+v", listed)
		}

		// 2. persona_tools_search discovers report_to_supervisor by exact name and query with its full schema.
		search := func(args map[string]any) map[string]json.RawMessage {
			t.Helper()
			res, err := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, args))
			if err != nil {
				t.Fatalf("persona_tools_search %v: %+v", args, err)
			}
			text, isErr := foldResultText(t, res)
			if isErr {
				t.Fatalf("persona_tools_search %v error: %s", args, text)
			}
			var reply struct {
				Tools []struct {
					Name        string          `json:"name"`
					InputSchema json.RawMessage `json:"inputSchema"`
				} `json:"tools"`
			}
			if err := json.Unmarshal([]byte(text), &reply); err != nil {
				t.Fatalf("decode search %v: %v (%s)", args, err, text)
			}
			out := make(map[string]json.RawMessage, len(reply.Tools))
			for _, item := range reply.Tools {
				out[item.Name] = item.InputSchema
			}
			return out
		}
		gotSchema, ok := search(map[string]any{"names": []string{"report_to_supervisor"}})["report_to_supervisor"]
		if !ok {
			t.Fatal("persona_tools_search by exact name did not return report_to_supervisor")
		}
		var a, b any
		if json.Unmarshal(gotSchema, &a) != nil || json.Unmarshal(reportSchema, &b) != nil || !reflect.DeepEqual(a, b) {
			t.Fatalf("report_to_supervisor schema = %s, want %s", gotSchema, reportSchema)
		}
		if _, ok := search(map[string]any{"query": "report_to_supervisor"})["report_to_supervisor"]; !ok {
			t.Fatal("persona_tools_search by query did not return report_to_supervisor")
		}

		// 3. persona_tool_call dispatches report_to_supervisor cleanly through mcp.call with findings intact.
		callRes, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, map[string]any{
			"name":      "report_to_supervisor",
			"arguments": map[string]any{"kind": "done", "text": "Read-only review complete", "findings": []any{}},
		}))
		if rerr != nil {
			t.Fatalf("persona_tool_call report_to_supervisor: %+v", rerr)
		}
		text, isErr := foldResultText(t, callRes)
		if isErr || text != "reported" {
			t.Fatalf("persona_tool_call report_to_supervisor = isErr=%v text=%q, want ok reported", isErr, text)
		}
		calls := rec.callRequests()
		if len(calls) != 1 || calls[0]["name"] != "report_to_supervisor" {
			t.Fatalf("node mcp.call requests = %+v, want one report_to_supervisor call", calls)
		}
	})

	// Verify toolfold never fabricates or permits report_to_supervisor when the
	// session's upstream tool directory did not grant it (ordinary agent sessions
	// receive report_to_supervisor from AgentTools and handle missing supervisors
	// inside the tool handler rather than via MCP refusal).
	t.Run("directories_without_report_to_supervisor_grant_cannot_discover_or_call_it", func(t *testing.T) {
		nonReportDirectoryTools := []foldNodeTool{
			{Name: "todo_decisions", Description: "Read task decisions.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
			{Name: "todo_repositories_get", Description: "Read linked task repositories.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true},
		}
		cases := []struct {
			name      string
			assistant string
			tools     []foldNodeTool
		}{
			{name: "assistant_directory_without_report_tool", assistant: "1", tools: foldMainLikeTools()},
			{name: "non_assistant_directory_without_report_tool", assistant: "0", tools: nonReportDirectoryTools},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("PERSONA_ASSISTANT", tc.assistant)
				rec := installFoldRecorder(t, foldReplyBody(t, "r-"+tc.name, true, tc.tools), []byte(`{"content":[{"type":"text","text":"should-not-run"}]}`))

				// 1. tools/list does not expose report_to_supervisor.
				listRes, rerr := handle(context.Background(), "test", listRequest())
				if rerr != nil {
					t.Fatalf("tools/list: %+v", rerr)
				}
				for _, tool := range listRes.(map[string]any)["tools"].([]map[string]any) {
					if tool["name"] == "report_to_supervisor" {
						t.Fatalf("directory without report_to_supervisor grant listed it: %+v", tool)
					}
				}

				// 2. persona_tools_search refuses to discover report_to_supervisor by both exact name and query.
				for _, args := range []map[string]any{
					{"names": []string{"report_to_supervisor"}},
					{"query": "report_to_supervisor"},
				} {
					res, err := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, args))
					if err != nil {
						t.Fatalf("search %v: %+v", args, err)
					}
					text, isErr := foldResultText(t, res)
					if isErr {
						t.Fatalf("search %v error: %s", args, text)
					}
					var reply struct {
						Tools []proto.Tool `json:"tools"`
					}
					if err := json.Unmarshal([]byte(text), &reply); err != nil {
						t.Fatalf("decode %v: %v", args, err)
					}
					if len(reply.Tools) != 0 {
						t.Fatalf("directory without report_to_supervisor grant leaked %+v for search %v", reply.Tools, args)
					}
				}

				// 3. persona_tool_call refuses report_to_supervisor without dispatching any node mcp.call.
				callRes, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, map[string]any{
					"name":      "report_to_supervisor",
					"arguments": map[string]any{"kind": "done", "text": "unauthorized", "findings": []any{}},
				}))
				if rerr != nil {
					t.Fatalf("persona_tool_call rpc error: %+v", rerr)
				}
				text, isErr := foldResultText(t, callRes)
				if !isErr {
					t.Fatalf("persona_tool_call unexpectedly succeeded without report_to_supervisor grant: %s", text)
				}
				if calls := rec.callRequests(); len(calls) != 0 {
					t.Fatalf("directory without report_to_supervisor grant dispatched node mcp.call requests: %+v", calls)
				}
			})
		}
	})
}

func TestSceneAgentFoldedToolsDiscoverableAndCallable(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("PERSONA_ASSISTANT", "0")
	t.Setenv("CODEX_THREAD_ID", "")
	for _, key := range []string{
		nodeclient.HerdrPaneEnv, nodeclient.HerdrCorePaneEnv, nodeclient.OrcaPaneEnv,
		nodeclient.OrcaLegacyPaneEnv, nodeclient.TernPaneEnv, nodeclient.RexPaneEnv,
	} {
		t.Setenv(key, "")
	}

	catalog := impactBaseCatalog(t)
	reply, _ := impactBuildManagerReply(t, toolfold.SceneAgent, catalog, nil, toolfold.SensitiveModeExclude, nil)
	body := foldReplyBody(t, "r-scene-agent-slim", true, reply)
	rec := installFoldRecorder(t, body, []byte(`{"content":[{"type":"text","text":"ok"}]}`))

	// 1. Direct tools/list exposes only the 3 universal SceneAgent core tools plus the 2 meta-tools.
	listRes, rerr := handle(context.Background(), "test", listRequest())
	if rerr != nil {
		t.Fatalf("tools/list: %+v", rerr)
	}
	listed := listRes.(map[string]any)["tools"].([]map[string]any)
	gotDirect := make([]string, 0, len(listed))
	for _, tool := range listed {
		gotDirect = append(gotDirect, tool["name"].(string))
	}
	slices.Sort(gotDirect)
	wantDirect := []string{"persona_tool_call", "persona_tools_search", "report_to_supervisor", "todo_decision_add", "todo_decisions"}
	if !slices.Equal(gotDirect, wantDirect) {
		t.Fatalf("SceneAgent direct tools = %v, want %v", gotDirect, wantDirect)
	}

	// 2. Folded-out specialized agent tools remain 100% discoverable via persona_tools_search with full schemas.
	foldedTools := []string{"todo_bind_thread", "todo_visual", "agent_communication", "todo_repositories_get"}
	searchRes, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, map[string]any{"names": foldedTools}))
	if rerr != nil {
		t.Fatalf("persona_tools_search: %+v", rerr)
	}
	searchText, isErr := foldResultText(t, searchRes)
	if isErr {
		t.Fatalf("persona_tools_search error: %s", searchText)
	}
	var found struct {
		Tools []struct {
			Name        string          `json:"name"`
			Direct      *bool           `json:"direct"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(searchText), &found); err != nil {
		t.Fatalf("decode search reply: %v", err)
	}
	foundByName := map[string]bool{}
	for _, item := range found.Tools {
		if item.Direct != nil && *item.Direct {
			t.Errorf("folded SceneAgent tool %s unexpectedly marked direct", item.Name)
		}
		if len(item.InputSchema) == 0 {
			t.Errorf("folded SceneAgent tool %s missing inputSchema", item.Name)
		}
		foundByName[item.Name] = true
	}
	for _, name := range foldedTools {
		if !foundByName[name] {
			t.Errorf("folded SceneAgent tool %s missing from persona_tools_search", name)
		}
	}

	// 3. Each folded-out tool dispatches cleanly through persona_tool_call under its original tool name.
	for _, name := range foldedTools {
		callRes, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, map[string]any{
			"name":      name,
			"arguments": map[string]any{},
		}))
		if rerr != nil {
			t.Fatalf("persona_tool_call %s: %+v", name, rerr)
		}
		if text, isErr := foldResultText(t, callRes); isErr || text != "ok" {
			t.Fatalf("persona_tool_call %s = isErr=%v text=%q", name, isErr, text)
		}
	}
	calls := rec.callRequests()
	if len(calls) != len(foldedTools) {
		t.Fatalf("dispatched %d calls, want %d (%+v)", len(calls), len(foldedTools), calls)
	}
	for i, name := range foldedTools {
		if calls[i]["name"] != name {
			t.Errorf("call %d unpacked as %v, want %s", i, calls[i]["name"], name)
		}
	}

	// 4. WithPeerCommunication(true) promotes agent_communication back to direct tools/list while keeping todo_bind_thread and todo_visual folded.
	peerReply, _ := impactBuildManagerReply(t, toolfold.SceneAgent, catalog, nil, toolfold.SensitiveModeExclude, nil, toolfold.WithPeerCommunication(true))
	peerBody := foldReplyBody(t, "r-scene-agent-peer", true, peerReply)
	installFoldRecorder(t, peerBody, nil)
	peerListRes, rerr := handle(context.Background(), "test", listRequest())
	if rerr != nil {
		t.Fatalf("peer tools/list: %+v", rerr)
	}
	peerListed := peerListRes.(map[string]any)["tools"].([]map[string]any)
	gotPeerDirect := make([]string, 0, len(peerListed))
	for _, tool := range peerListed {
		gotPeerDirect = append(gotPeerDirect, tool["name"].(string))
	}
	slices.Sort(gotPeerDirect)
	wantPeerDirect := []string{"agent_communication", "persona_tool_call", "persona_tools_search", "report_to_supervisor", "todo_decision_add", "todo_decisions"}
	if !slices.Equal(gotPeerDirect, wantPeerDirect) {
		t.Fatalf("SceneAgent peer-comm direct tools = %v, want %v", gotPeerDirect, wantPeerDirect)
	}
}
