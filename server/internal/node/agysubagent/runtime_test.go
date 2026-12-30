package agysubagent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompanionToolUseIDMatchesJSMapFormula(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	sub2 := "33333333-3333-4333-8333-333333333333"
	subNoTs := "44444444-4444-4444-8444-444444444444"
	subBranch := "55555555-5555-4555-8555-555555555555"
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ts1 := "2026-12-20T11:58:00.123456Z"
	tsBranch := "2026-12-20T11:59:00Z"
	branch := "abcdef0123456789abcd"
	idx := func(n int) *int { return &n }

	steps := []Step{
		// Parallel invoke_subagent calls with created_at and empty branch.
		NewStep(2, idx(1), "PLANNER_RESPONSE", "DONE", ts1, "", "", "", "2@pane-hash", "", false, []*ToolCall{
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"API Analyst","TypeName":"research"}`)),
			NewToolCall("default_api:invoke_subagent", json.RawMessage(`{"Role":"Test Verifier","TypeName":"self"}`)),
		}),
		NewStep(3, idx(2), "GENERIC", "DONE", ts1, "", `Created the following subagent: {"conversationId":"`+sub1+`"}`, "", "", "", false, nil),
		NewStep(4, idx(3), "GENERIC", "DONE", ts1, "", `Created the following subagent: {"conversationId":"`+sub2+`"}`, "", "", "", false, nil),
		// Empty created_at and empty branch -> call_<seq>_<k>.
		NewStep(5, idx(4), "PLANNER_RESPONSE", "DONE", "", "", "", "", "5@pane-hash-empty", "", false, []*ToolCall{
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"No Timestamp Worker"}`)),
		}),
		NewStep(6, idx(5), "GENERIC", "DONE", "", "", `conversationId=`+subNoTs, "", "", "", false, nil),
		// Rewound branch -> sha256(created_at + "\n" + branch)[:20].
		NewStep(7, idx(6), "PLANNER_RESPONSE", "DONE", tsBranch, "", "", "", "7@pane-hash-branch", branch, false, []*ToolCall{
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Rewound Branch Worker"}`)),
		}),
		NewStep(8, idx(7), "GENERIC", "DONE", tsBranch, "", `conversationId=`+subBranch, "", "", "", false, nil),
	}

	res := Extract(parent, steps, nil, now)
	wantDigest1 := sha256.Sum256([]byte(ts1 + "\n"))
	wantDigestBranch := sha256.Sum256([]byte(tsBranch + "\n" + branch))
	wantCalls := map[string]string{
		sub1:      fmt.Sprintf("call_2@%x_0", wantDigest1[:10]),
		sub2:      fmt.Sprintf("call_2@%x_1", wantDigest1[:10]),
		subNoTs:   "call_5_0",
		subBranch: fmt.Sprintf("call_7@%x_0", wantDigestBranch[:10]),
	}
	// Cross-checked against integrations/antigravity/lib/map.js stepsToItems/stepIdentity.
	if wantCalls[sub1] != "call_2@61da95c52bb7151b1622_0" || wantCalls[subBranch] != "call_7@0fe30e69eae6889d7107_0" {
		t.Fatalf("expected JS parity digest mismatch: sub1=%q subBranch=%q", wantCalls[sub1], wantCalls[subBranch])
	}

	// Pane Apply preserves pane step.key tool_use_id.
	paneSubs := Apply("agy-w1-p1", false, res.Subagents(), now)
	paneByID := map[string]proto.Subagent{}
	for _, s := range paneSubs {
		paneByID[s.ID] = s
	}
	if paneByID[sub1].ToolUseID != "call_2@pane-hash_0" || paneByID[sub2].ToolUseID != "call_2@pane-hash_1" {
		t.Fatalf("pane ToolUseID changed: sub1=%q sub2=%q", paneByID[sub1].ToolUseID, paneByID[sub2].ToolUseID)
	}

	// Runtime ApplyRuntime rewrites ToolUseID to match the ACP companion map.js formula.
	rtSubs := ApplyRuntime("agy-"+parent, "antigravity", false, res, nil, nil, now)
	if len(rtSubs) != 4 {
		t.Fatalf("ApplyRuntime len = %d, want 4: %+v", len(rtSubs), rtSubs)
	}
	for _, s := range rtSubs {
		if want := wantCalls[s.ID]; s.ToolUseID != want {
			t.Errorf("sub %s ToolUseID = %q, want %q", s.ID, s.ToolUseID, want)
		}
		if wantSID := "agy-" + parent + "@" + s.ID; s.SessionID != wantSID {
			t.Errorf("sub %s SessionID = %q, want %q", s.ID, s.SessionID, wantSID)
		}
	}
}

func TestApplyRuntimeReconcilesLiveStateAndMetadata(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	subLong := "22222222-2222-4222-8222-222222222222"
	subBlocked := "33333333-3333-4333-8333-333333333333"
	subGhost := "44444444-4444-4444-8444-444444444444"
	subFreshEmpty := "55555555-5555-4555-8555-555555555555"
	subTranscriptOnly := "66666666-6666-4666-8666-666666666666"
	subResumed := "77777777-7777-4777-8777-777777777777"

	tStart := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	now := tStart.Add(35 * time.Minute) // past 20m StaleRunningAfter
	idx := func(n int) *int { return &n }

	steps := []Step{
		// subLong started 35m ago and sent an interim message at +5m, yet sibling row is still working.
		NewStep(1, idx(0), "PLANNER_RESPONSE", "DONE", tStart.Format(time.RFC3339), "", "", "", "1@p", "", false, []*ToolCall{
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Long Worker","TypeName":"self"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Approval Worker","TypeName":"self"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Silent Finisher","TypeName":"research"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Fresh Spawn","TypeName":"research"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Transcript Fallback","TypeName":"self"}`)),
			NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Resumed Worker","TypeName":"self"}`)),
		}),
		NewStep(2, idx(1), "GENERIC", "DONE", tStart.Format(time.RFC3339), "", "conversationId="+subLong, "", "", "", false, nil),
		NewStep(3, idx(2), "GENERIC", "DONE", tStart.Format(time.RFC3339), "", "conversationId="+subBlocked, "", "", "", false, nil),
		NewStep(4, idx(3), "GENERIC", "DONE", tStart.Add(30*time.Minute).Format(time.RFC3339), "", "conversationId="+subGhost, "", "", "", false, nil),
		NewStep(5, idx(4), "GENERIC", "DONE", tStart.Add(34*time.Minute).Format(time.RFC3339), "", "conversationId="+subFreshEmpty, "", "", "", false, nil),
		NewStep(6, idx(5), "GENERIC", "DONE", tStart.Add(30*time.Minute).Format(time.RFC3339), "", "conversationId="+subTranscriptOnly, "", "", "", false, nil),
		NewStep(7, idx(6), "GENERIC", "DONE", tStart.Format(time.RFC3339), "", "conversationId="+subResumed, "", "", "", false, nil),
		// Interim message from subLong marked Running=false in parent transcript.
		NewStep(8, idx(7), "SYSTEM_MESSAGE", "DONE", tStart.Add(5*time.Minute).Format(time.RFC3339), "",
			"[Message] sender="+subLong+" content=Halfway through scan", "", "", "", false, nil),
		// Parent sends a follow-up to subResumed at +34m while its sibling row still holds the old +10m idle reply.
		NewStep(9, idx(8), "PLANNER_RESPONSE", "DONE", tStart.Add(34*time.Minute).Format(time.RFC3339), "", "", "", "9@p", "", false, []*ToolCall{
			NewToolCall("send_message", json.RawMessage(`{"Recipient":"`+subResumed+`","Message":"Continue"}`)),
		}),
		NewStep(10, idx(9), "GENERIC", "DONE", tStart.Add(34*time.Minute).Format(time.RFC3339), "", `Message sent to "`+subResumed+`".`, "", "", "", false, nil),
	}

	// Extract at tStart+34m (as cached before now), then ApplyRuntime at now.
	extracted := Extract(parent, steps, nil, tStart.Add(34*time.Minute))

	longRow := proto.Session{
		SessionID:        "agy-work-" + subLong,
		SourceInstanceID: "antigravity-work",
		Status:           proto.StatusWorking,
		Model:            "gemini-2.5-pro",
		ContextTokens:    12000,
		Activity:         "Running integration tests",
		UpdatedAt:        now.Add(-10 * time.Second),
	}
	longRow.SetOutputTokens(800)

	blockedRow := proto.Session{
		SessionID:        "agy-work-" + subBlocked,
		SourceInstanceID: "antigravity-work",
		Status:           proto.StatusBlocked,
		Model:            "gemini-2.5-pro",
		Activity:         "Waiting for command approval",
		UpdatedAt:        now.Add(-5 * time.Second),
	}

	ghostRow := proto.Session{
		SessionID:        "agy-work-" + subGhost,
		SourceInstanceID: "antigravity-work",
		Status:           proto.StatusIdle,
		Model:            "gemini-2.5-flash",
		ContextTokens:    4500,
		LastText:         "Audit complete: no regressions found.\nSecond line omitted.",
		UpdatedAt:        tStart.Add(32 * time.Minute),
	}

	freshEmptyRow := proto.Session{
		SessionID:        "agy-work-" + subFreshEmpty,
		SourceInstanceID: "antigravity-work",
		Status:           proto.StatusIdle,
		Rev:              1767000000000, // runtime.js sets rev from mtimeMs before any reply lands
		UpdatedAt:        tStart.Add(34*time.Minute + 2*time.Second),
	}

	resumedOldIdleRow := proto.Session{
		SessionID:        "agy-work-" + subResumed,
		SourceInstanceID: "antigravity-work",
		Status:           proto.StatusIdle,
		LastText:         "First round done",
		UpdatedAt:        tStart.Add(10 * time.Minute), // older than send_message at +34m
	}

	otherInstanceRow := proto.Session{
		SessionID:        "desktop-agy-" + subTranscriptOnly,
		SourceInstanceID: "antigravity-desktop", // must NOT match antigravity-work
		Status:           proto.StatusDone,
		Model:            "wrong-instance-model",
		UpdatedAt:        now,
	}

	rows := []proto.Session{longRow, blockedRow, ghostRow, freshEmptyRow, resumedOldIdleRow, otherInstanceRow}

	readCalls := 0
	readChild := func(subID string) (ChildMeta, bool) {
		readCalls++
		if subID == subTranscriptOnly {
			return NewChildMeta("gemini-fallback", 9100, now.Add(-30*time.Second), "Still scanning files", "Reading server/main.go"), true
		}
		return ChildMeta{}, false
	}

	got := ApplyRuntime("agy-work-"+parent, "antigravity-work", false, extracted, rows, readChild, now)
	byID := map[string]proto.Subagent{}
	for _, s := range got {
		byID[s.ID] = s
	}

	// subLong: survives >20m and interim message via sibling StatusWorking; gets model, tokens, activity, fresh UpdatedAt.
	if s := byID[subLong]; !s.Running || s.Model != "gemini-2.5-pro" || s.Tokens != 12800 || s.LastTool == nil || s.LastTool.Summary != "Running integration tests" || !s.UpdatedAt.Equal(longRow.UpdatedAt) {
		t.Fatalf("subLong = %+v", s)
	}
	// subBlocked: StatusBlocked stays running so approval-waiting subagent remains visible as active.
	if s := byID[subBlocked]; !s.Running || s.LastTool == nil || s.LastTool.Summary != "Waiting for command approval" {
		t.Fatalf("subBlocked = %+v", s)
	}
	// subGhost: sibling StatusIdle + LastText after launch clears ghost Running and copies single-line preview.
	if s := byID[subGhost]; s.Running || s.Model != "gemini-2.5-flash" || s.Tokens != 4500 || s.LastText != "Audit complete: no regressions found." || s.LastTool != nil {
		t.Fatalf("subGhost = %+v", s)
	}
	// subFreshEmpty: brand-new StatusIdle row with huge rev and no LastText stays running.
	if s := byID[subFreshEmpty]; !s.Running {
		t.Fatalf("subFreshEmpty prematurely cleared running: %+v", s)
	}
	// subResumed: older idle reply before send_message does NOT prematurely clear running.
	if s := byID[subResumed]; !s.Running {
		t.Fatalf("subResumed cleared running from pre-send_message idle row: %+v", s)
	}
	// subTranscriptOnly: ignores unrelated SourceInstanceID row; enriched via child transcript fallback.
	if s := byID[subTranscriptOnly]; !s.Running || s.Model != "gemini-fallback" || s.Tokens != 9100 || s.LastTool == nil || s.LastTool.Summary != "Reading server/main.go" {
		t.Fatalf("subTranscriptOnly = %+v", s)
	}

	// parentStopped overrides all running flags to false.
	stopped := ApplyRuntime("agy-work-"+parent, "antigravity-work", true, extracted, rows, nil, now)
	for _, s := range stopped {
		if s.Running {
			t.Errorf("stopped parent left %s running", s.ID)
		}
	}
}
