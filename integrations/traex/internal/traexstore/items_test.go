package traexstore

import (
	"testing"

	"github.com/nwverse/persona/integrations/codex-sdk-go/rollout"
)

// P2-7: id-less legacy agent_message records get distinct position identities
// for distinct records but a stable identity on repeated scans of one record.
func TestRound2LegacyAgentMessageIdentity(t *testing.T) {
	first := legacyAgentMessageID(agentEvent("turn-1", 120, "same reply"))
	second := legacyAgentMessageID(agentEvent("turn-2", 240, "same reply"))
	if first == "" || second == "" {
		t.Fatalf("expected synthetic ids, got %q %q", first, second)
	}
	if first == second {
		t.Fatalf("identical text in different turns collapsed to %q", first)
	}
	// Re-scanning the same physical line is stable.
	if again := legacyAgentMessageID(agentEvent("turn-1", 120, "same reply")); again != first {
		t.Fatalf("same record id unstable: %q vs %q", again, first)
	}

	// eventToItems projects the synthetic id onto the wire item.
	ev := agentEvent("turn-9", 77, "legacy text")
	items := eventToItems(ev, 1)
	if len(items) != 1 || items[0].ID == "" {
		t.Fatalf("expected one id-bearing item, got %+v", items)
	}
}

func decodeRolloutLine(t *testing.T, line string) *rollout.Event {
	t.Helper()
	ev, err := rollout.Decode([]byte(line), 1)
	if err != nil {
		t.Fatalf("rollout.Decode: %v", err)
	}
	return ev
}

func TestEventToItemsProjectsItemCompletedAndSkipsStartedAndDeveloper(t *testing.T) {
	lines := []string{
		// Internal developer instructions must not become visible transcript items.
		`{"timestamp":"2026-12-21T10:00:00Z","type":"response_item","payload":{"type":"message","id":"dev-1","role":"developer","content":[{"type":"input_text","text":"<permissions instructions>"}]}}`,
		// item_started must be ignored so it neither duplicates nor squats on item IDs.
		`{"timestamp":"2026-12-21T10:00:01Z","type":"event_msg","payload":{"type":"item_started","item":{"type":"CommandExecution","id":"cmd-1","command":["go","test"],"status":"in_progress"}}}`,
		// Real Codex/traex item_completed PascalCase records (including capitalized "Text").
		`{"timestamp":"2026-12-21T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u-1","content":[{"type":"text","text":"run tests"}]}}}`,
		`{"timestamp":"2026-12-21T10:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","id":"r-1","summary_text":["check test failures"]}}}`,
		`{"timestamp":"2026-12-21T10:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a-1","content":[{"type":"Text","text":"Running tests now."}]}}}`,
		`{"timestamp":"2026-12-21T10:00:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd-1","command":["go","test"],"status":"completed","stderr":"FAIL: boom\n","exit_code":1}}}`,
		`{"timestamp":"2026-12-21T10:00:06Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"fc-1","changes":{"a.go":{"type":"update","unified_diff":"@@ -1 +1 @@"}}}}}`,
		`{"timestamp":"2026-12-21T10:00:07Z","type":"response_item","payload":{"type":"mcp_tool_call","id":"mcp-1","server":"docs","tool":"search","arguments":{"q":"paging"},"result":{"hits":2}}}`,
	}

	events := make([]*rollout.Event, 0, len(lines))
	for _, l := range lines {
		events = append(events, decodeRolloutLine(t, l))
	}
	items := eventsToItems(events)

	// Expect: u-1 (user text), r-1 (thinking), a-1 (assistant text),
	// cmd-1 (tool_call) + cmd-1:result (tool_result with IsError=true + stderr),
	// fc-1 (file_change tool_call), mcp-1 (tool_call) + mcp-1:result (tool_result).
	if len(items) != 8 {
		t.Fatalf("projected %d items, want 8: %+v", len(items), items)
	}
	if items[0].ID != "u-1" || items[0].Role != "user" || items[0].Kind != "text" || items[0].Text != "run tests" {
		t.Fatalf("items[0] = %+v, want user text u-1", items[0])
	}
	if items[1].ID != "r-1" || items[1].Kind != "thinking" || items[1].Text != "check test failures" {
		t.Fatalf("items[1] = %+v, want thinking r-1", items[1])
	}
	if items[2].ID != "a-1" || items[2].Role != "assistant" || items[2].Kind != "text" || items[2].Text != "Running tests now." {
		t.Fatalf("items[2] = %+v, want assistant text a-1", items[2])
	}
	if items[3].ID != "cmd-1" || items[3].Kind != "tool_call" || items[3].ToolName != "shell" || items[3].ToolUseID != "cmd-1" {
		t.Fatalf("items[3] = %+v, want shell tool_call cmd-1", items[3])
	}
	if items[4].ID != "cmd-1:result" || items[4].Kind != "tool_result" || items[4].ToolUseID != "cmd-1" || !items[4].IsError || items[4].Text != "FAIL: boom" {
		t.Fatalf("items[4] = %+v, want error tool_result with stderr", items[4])
	}
	if items[5].ID != "fc-1" || items[5].Kind != "tool_call" || items[5].ToolName != "file_change" {
		t.Fatalf("items[5] = %+v, want file_change fc-1", items[5])
	}
	if items[6].ID != "mcp-1" || items[6].Kind != "tool_call" || items[6].ToolName != "docs:search" || items[6].ToolUseID != "mcp-1" {
		t.Fatalf("items[6] = %+v, want mcp tool_call docs:search", items[6])
	}
	if items[7].ID != "mcp-1:result" || items[7].Kind != "tool_result" || items[7].ToolUseID != "mcp-1" || items[7].Text != `{"hits":2}` {
		t.Fatalf("items[7] = %+v, want mcp tool_result", items[7])
	}
}

func agentEvent(turnID string, offset int64, text string) *rollout.Event {
	return &rollout.Event{Offset: offset, PayloadType: rollout.PayloadAgentMessage,
		Message: &rollout.MessageEvent{Type: rollout.PayloadAgentMessage, TurnID: turnID, Message: text}}
}
