package agysubagent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestExtractLifecycleAndAuthorization(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	sub2 := "33333333-3333-4333-8333-333333333333"
	subOld := "44444444-4444-4444-8444-444444444444"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	steps := []Step{
		// Old finished subagent > 24h ago: still in Children (authorized for deep link) but omitted from live Subagents list.
		{
			seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: now.Add(-30 * time.Hour).Format(time.RFC3339), key: "1",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Old Worker","TypeName":"research"}`))},
		},
		{
			seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: now.Add(-30 * time.Hour).Format(time.RFC3339),
			content: `{"conversationId":"` + subOld + `"}`,
		},
		// Recent parallel subagents: sub1 finishes via idle notice, sub2 stays running.
		{
			seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: now.Add(-5 * time.Minute).Format(time.RFC3339), key: "3",
			toolCalls: []*ToolCall{
				NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Codebase Researcher","TypeName":"research"}`)),
				NewToolCall("default_api:invoke_subagent", json.RawMessage(`{"Role":"Test Runner","TypeName":"self"}`)),
			},
		},
		{
			seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
			content: "Created At: 2026-12-15T18:55:00Z\nOutput:\nconversationId=" + sub1 + " parent=" + parent,
		},
		{
			seq: 5, index: idx(4), typ: "GENERIC", status: "DONE", createdAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
			content: "conversationId=" + sub2,
		},
		{
			seq: 6, index: idx(5), typ: "SYSTEM_MESSAGE", createdAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle. This was the subagent's most recent response:\nFound 3 root causes.\n</SYSTEM_MESSAGE>",
		},
	}

	res := Extract(parent, steps, nil, now)
	if !res.HasInvoke() {
		t.Fatal("HasInvoke = false, want true")
	}
	children := res.Children()
	if !children[sub1] || !children[sub2] || !children[subOld] || children[parent] {
		t.Fatalf("unexpected Children set: %+v", children)
	}
	subs := res.Subagents()
	if len(subs) != 2 {
		t.Fatalf("Subagents len = %d, want 2 (subOld pruned): %+v", len(subs), subs)
	}
	// Running sub2 sorts first, then finished sub1 with idle preview.
	if subs[0].ID != sub2 || !subs[0].Running || subs[0].Description != "Test Runner" || subs[0].ToolUseID != "call_3_1" {
		t.Fatalf("Subagents[0] = %+v, want running sub2", subs[0])
	}
	if subs[1].ID != sub1 || subs[1].Running || subs[1].Description != "Codebase Researcher" || subs[1].LastText != "Found 3 root causes." {
		t.Fatalf("Subagents[1] = %+v, want idle sub1 with preview", subs[1])
	}

	applied := Apply("agy-w1-p2", false, subs, now)
	if len(applied) != 2 || applied[0].SessionID != "agy-w1-p2@"+sub2 || !applied[0].Running {
		t.Fatalf("Apply(working) = %+v", applied)
	}
	stopped := Apply("agy-w1-p2", true, subs, now)
	if len(stopped) != 2 || stopped[0].Running || stopped[1].Running {
		t.Fatalf("Apply(offline) left running subagent: %+v", stopped)
	}
	// Cached entry ages out dynamically past 20m (running->false) and 24h (pruned).
	aged := Apply("agy-w1-p2", false, subs, now.Add(30*time.Minute))
	if len(aged) != 2 || aged[0].Running || aged[1].Running {
		t.Fatalf("Apply(+30m) left stale running subagent: %+v", aged)
	}
	if expired := Apply("agy-w1-p2", false, subs, now.Add(25*time.Hour)); len(expired) != 0 {
		t.Fatalf("Apply(+25h) = %+v, want empty", expired)
	}
}

func TestExtractManageSubagentsAndStaleCutoff(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	// Explicit kill marks sub1 not running.
	killed := Extract(parent, []Step{
		{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker"}`))}},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: now.Add(-2 * time.Minute).Format(time.RFC3339), content: sub1},
		{seq: 3, index: idx(2), typ: "PLANNER_RESPONSE", createdAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
			toolCalls: []*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill","ConversationIds":["`+sub1+`"]}`))}},
		{seq: 4, index: idx(3), typ: "GENERIC", status: "DONE", createdAt: now.Add(-1 * time.Minute).Format(time.RFC3339), content: "Killed"},
	}, nil, now)
	if len(killed.Subagents()) != 1 || killed.Subagents()[0].Running {
		t.Fatalf("killed subagent still running: %+v", killed.Subagents())
	}

	// Running subagent silent for >20m is marked not running.
	stale := Extract(parent, []Step{
		{seq: 1, index: idx(0), typ: "PLANNER_RESPONSE", createdAt: now.Add(-25 * time.Minute).Format(time.RFC3339),
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Stale"}`))}},
		{seq: 2, index: idx(1), typ: "GENERIC", status: "DONE", createdAt: now.Add(-25 * time.Minute).Format(time.RFC3339), content: sub1},
	}, nil, now)
	if len(stale.Subagents()) != 1 || stale.Subagents()[0].Running {
		t.Fatalf("stale subagent still running: %+v", stale.Subagents())
	}
}

func TestSplitID(t *testing.T) {
	p, sub, ok := SplitID("agy-w1-p2@22222222-2222-4222-8222-222222222222")
	if !ok || p != "agy-w1-p2" || sub != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("SplitID valid = (%q, %q, %v)", p, sub, ok)
	}
	if _, _, ok := SplitID("11111111-1111-4111-8111-111111111111@agent-abc"); ok {
		t.Fatal("non-UUID Claude subagent ID must not match AGY SplitID")
	}
	if _, _, ok := SplitID("@22222222-2222-4222-8222-222222222222"); ok {
		t.Fatal("empty parent must fail SplitID")
	}
}

func TestExtractOutOfOrderTruncatedAndReferences(t *testing.T) {
	const (
		parentID    = "11111111-2222-4333-8444-555555555555"
		refInvoke   = "eeeeeeee-1111-4222-8333-444444444441"
		refOutOrder = "eeeeeeee-1111-4222-8333-444444444442"
		refTrunc    = "eeeeeeee-1111-4222-8333-444444444443"
		refSendMsg  = "eeeeeeee-1111-4222-8333-444444444444"
		refManage   = "eeeeeeee-1111-4222-8333-444444444445"
		mentioned   = "ffffffff-1111-4222-8333-444444444441"
		viewedFile  = "ffffffff-1111-4222-8333-444444444442"
	)
	idx := func(n int) *int { return &n }
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	steps := []Step{
		{seq: 1, index: idx(0), typ: "USER_INPUT", content: "Investigate " + mentioned},
		{seq: 2, index: idx(1), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("view_file", json.RawMessage(`{"AbsolutePath":"notes.txt"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Prompt":"check"}`)),
		}},
		{seq: 3, index: idx(2), typ: "GENERIC", content: "contains " + viewedFile},
		{seq: 4, index: idx(3), typ: "GENERIC", content: "Subagent started: conversationId=" + refInvoke},
		{seq: 5, index: idx(4), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("run_command", json.RawMessage(`{"CommandLine":"sleep 5"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Prompt":"parallel"}`)),
		}},
		{seq: 6, index: idx(6), typ: "GENERIC", content: "conversationId: " + refOutOrder},
		{seq: 7, index: idx(7), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("invoke_subagent", json.RawMessage(`{"Prompt":"truncated"}`)),
		}},
		{seq: 8, index: idx(8), typ: "GENERIC", content: "truncated preview", truncatedContent: true},
		{seq: 9, index: idx(9), typ: "PLANNER_RESPONSE", toolCalls: []*ToolCall{
			NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+refSendMsg+`","Message":"hi"}`)),
			NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill","ConversationIds":["`+refManage+`"]}`)),
		}},
	}
	res := Extract(parentID, steps, func(step int) string {
		if step == 8 {
			return "Created At: 2026-11-01\nOutput:\nconversationId: " + refTrunc + "\n"
		}
		return ""
	}, now)
	if !res.HasInvoke() {
		t.Fatal("expected HasInvoke=true")
	}
	for _, want := range []string{refInvoke, refOutOrder, refTrunc, refSendMsg, refManage} {
		if !res.Children()[want] {
			t.Errorf("missing child %s in %v", want, res.Children())
		}
	}
	for _, reject := range []string{mentioned, viewedFile} {
		if res.Children()[reject] {
			t.Errorf("unexpected non-subagent UUID %s in %v", reject, res.Children())
		}
	}
}
