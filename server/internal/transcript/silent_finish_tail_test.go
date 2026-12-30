package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestFoldBackgroundFoldsSilentSupervisionTrailingGenerationError(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	items := []proto.Item{
		{
			ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
			Text:   "<persona-supervision level=\"triage\" />\ncheck task",
		},
		{
			ID: "call1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: "sf-1",
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Task is healthy."}`),
		},
		{
			ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
			ToolUseID: "sf-1",
			Text:      `{"level":"triage","summary":"Task is healthy.","visibility":"silent"}`,
		},
		{
			ID: "err1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: base.Add(3 * time.Second),
			IsError: true,
			Text:    "API Error: response encountered a generation error",
		},
	}

	if !CompletedSilentSupervisionRound(items) {
		t.Fatal("CompletedSilentSupervisionRound = false, want true")
	}

	folded := FoldBackground(items, BackgroundFoldOptions{})
	if len(folded) != 1 || folded[0].Kind != proto.KindFold {
		t.Fatalf("expected silent supervision round with trailing generation error to fold into 1 KindFold item, got %+v", folded)
	}
}

func TestFoldBackgroundKeepsInterruptAfterSilentFinishOpen(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	items := []proto.Item{
		{
			ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
			Text:   "<persona-supervision level=\"triage\" />\ncheck task",
		},
		{
			ID: "call1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: "sf-1",
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Task is healthy."}`),
		},
		{
			ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
			ToolUseID: "sf-1",
			Text:      `{"level":"triage","summary":"Task is healthy.","visibility":"silent"}`,
		},
		{
			ID: "err1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: base.Add(3 * time.Second),
			IsError: true,
			Text:    "API Error: response encountered a generation error",
		},
		{
			ID: "int1", Seq: 5, Role: "system", Kind: proto.KindNotice, TS: base.Add(4 * time.Second),
			Text: InterruptedNotice,
		},
	}

	if !CompletedSilentSupervisionRound(items) {
		t.Fatal("CompletedSilentSupervisionRound = false, want true for the paired receipt")
	}
	folded := FoldBackground(items, BackgroundFoldOptions{})
	if len(folded) == 1 && folded[0].Kind == proto.KindFold {
		t.Fatalf("expected interrupt after silent finish to stay visible, got folded %+v", folded)
	}
}

func TestCompletedSilentSupervisionRoundRejectsNoopDowngradedAndToolError(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	opening := proto.Item{
		ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
		Source: &proto.MessageSource{Kind: proto.SourceSupervision},
		Text:   "<persona-supervision level=\"triage\" />\ncheck task",
	}
	call := func(id string) proto.Item {
		return proto.Item{
			ID: id + "-call", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: id,
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Done."}`),
		}
	}
	receipt := func(id, body string, isError bool) proto.Item {
		return proto.Item{
			ID: id + "-res", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
			ToolUseID: id, Text: body, IsError: isError,
		}
	}

	cases := []struct {
		name  string
		items []proto.Item
	}{
		{
			name: "noop silent receipt",
			items: []proto.Item{opening, call("noop"),
				receipt("noop", `{"visibility":"silent","noop":true,"summary":"Done."}`, false)},
		},
		{
			name: "downgraded silent receipt",
			items: []proto.Item{opening, call("down"),
				receipt("down", `{"visibility":"silent","downgraded":true,"summary":"Done."}`, false)},
		},
		{
			name: "failed sibling tool after receipt",
			items: []proto.Item{
				opening, call("sf"),
				receipt("sf", `{"visibility":"silent","summary":"Done."}`, false),
				{
					ID: "work-call", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(3 * time.Second),
					ToolName:  "mcp__persona__agent_send",
					ToolUseID: "work-1",
				},
				{
					ID: "work-err", Seq: 5, Role: "user", Kind: proto.KindToolResult, TS: base.Add(4 * time.Second),
					ToolUseID: "work-1", IsError: true, Text: "tool failed",
				},
			},
		},
		{
			name: "noop receipt followed by a valid silent receipt",
			items: []proto.Item{
				opening,
				call("noop"),
				receipt("noop", `{"visibility":"silent","noop":true,"summary":"Done."}`, false),
				{
					ID: "sf2-call", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(3 * time.Second),
					ToolName:  "mcp__persona__supervision_finish",
					ToolUseID: "sf-2",
					ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Done again."}`),
				},
				{
					ID: "sf2-res", Seq: 5, Role: "user", Kind: proto.KindToolResult, TS: base.Add(4 * time.Second),
					ToolUseID: "sf-2",
					Text:      `{"visibility":"silent","summary":"Done again."}`,
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if CompletedSilentSupervisionRound(tc.items) {
				t.Fatalf("CompletedSilentSupervisionRound = true for %s, want false", tc.name)
			}
		})
	}
}

func TestFoldBackgroundKeepsInterruptBeforeSilentFinishOpen(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	items := []proto.Item{
		{
			ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
			Text:   "<persona-supervision level=\"triage\" />\ncheck task",
		},
		{
			ID: "int0", Seq: 2, Role: "system", Kind: proto.KindNotice, TS: base.Add(time.Second),
			Text: InterruptedNotice,
		},
		{
			ID: "call1", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(2 * time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: "sf-1",
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Task is healthy."}`),
		},
		{
			ID: "res1", Seq: 4, Role: "user", Kind: proto.KindToolResult, TS: base.Add(3 * time.Second),
			ToolUseID: "sf-1",
			Text:      `{"level":"triage","summary":"Task is healthy.","visibility":"silent"}`,
		},
	}

	if CompletedSilentSupervisionRound(items) {
		t.Fatal("CompletedSilentSupervisionRound = true when InterruptedNotice preceded silent finish, want false")
	}
	folded := FoldBackground(items, BackgroundFoldOptions{})
	if len(folded) == 1 && folded[0].Kind == proto.KindFold {
		t.Fatalf("expected interrupt before silent finish to stay visible, got folded %+v", folded)
	}
}

func TestAssessTurnResumeTreatsSilentFinishPlusTrailingNoiseAsAnswered(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	relayID := "relay-0c311b816475ce7277945ad4"
	items := []proto.Item{
		{
			ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
			Text: "<persona-context kind=\"message-source\" title=\"\">\n{\"kind\":\"supervision\",\"relay_id\":\"" + relayID + "\"}\n</persona-context>\ncheck task",
		},
		{
			ID: "call1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
			ToolName:  "mcp__persona__supervision_finish",
			ToolUseID: "sf-1",
			ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Done."}`),
		},
		{
			ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
			ToolUseID: "sf-1",
			Text:      `{"level":"triage","summary":"Done.","visibility":"silent"}`,
		},
		{
			ID: "err1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: base.Add(3 * time.Second),
			IsError: true,
			Text:    "API Error: response encountered a generation error",
		},
		{
			ID: "int1", Seq: 5, Role: "system", Kind: proto.KindNotice, TS: base.Add(4 * time.Second),
			Text: InterruptedNotice,
		},
	}

	_, reason := AssessTurnResume(items, false, SystemTurnClientIDPrefix+relayID)
	if reason != TurnResumeAlreadyAnswered {
		t.Fatalf("AssessTurnResume reason = %q, want %q", reason, TurnResumeAlreadyAnswered)
	}
}

func TestFoldBackgroundKeepsGenerationErrorAfterLaterOrdinaryTool(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	opening := proto.Item{
		ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
		Source: &proto.MessageSource{Kind: proto.SourceSupervision},
		Text:   "<persona-supervision level=\"triage\" />\ncheck task",
	}
	finishCall := proto.Item{
		ID: "call1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
		ToolName:  "mcp__persona__supervision_finish",
		ToolUseID: "sf-1",
		ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Task is healthy."}`),
	}
	finishRes := proto.Item{
		ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
		ToolUseID: "sf-1",
		Text:      `{"level":"triage","summary":"Task is healthy.","visibility":"silent"}`,
	}
	laterCall := proto.Item{
		ID: "call2", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(3 * time.Second),
		ToolName:  "mcp__persona__agent_send",
		ToolUseID: "work-1",
		ToolInput: json.RawMessage(`{"text":"continue"}`),
	}
	laterRes := proto.Item{
		ID: "res2", Seq: 5, Role: "user", Kind: proto.KindToolResult, TS: base.Add(4 * time.Second),
		ToolUseID: "work-1",
		Text:      `{"ok":true}`,
	}
	genErr := proto.Item{
		ID: "err1", Seq: 6, Role: "assistant", Kind: proto.KindText, TS: base.Add(5 * time.Second),
		IsError: true,
		Text:    "API Error: response encountered a generation error",
	}

	cases := []struct {
		name  string
		items []proto.Item
	}{
		{
			name:  "sequential ordinary tool succeeds after silent receipt",
			items: []proto.Item{opening, finishCall, finishRes, laterCall, laterRes, genErr},
		},
		{
			name: "parallel ordinary tool result completes after silent receipt",
			items: []proto.Item{
				opening,
				finishCall,
				{
					ID: "call2", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(2 * time.Second),
					ToolName:  "mcp__persona__agent_send",
					ToolUseID: "work-1",
					ToolInput: json.RawMessage(`{"text":"continue"}`),
				},
				{
					ID: "res1", Seq: 4, Role: "user", Kind: proto.KindToolResult, TS: base.Add(3 * time.Second),
					ToolUseID: "sf-1",
					Text:      `{"level":"triage","summary":"Task is healthy.","visibility":"silent"}`,
				},
				laterRes,
				genErr,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if CompletedSilentSupervisionRound(tc.items) {
				t.Fatalf("CompletedSilentSupervisionRound = true for %s, want false", tc.name)
			}
			folded := FoldBackground(tc.items, BackgroundFoldOptions{})
			if len(folded) == 1 && folded[0].Kind == proto.KindFold {
				t.Fatalf("expected generation error after later ordinary tool to stay visible, got folded %+v", folded)
			}
			foundErr := false
			for _, it := range folded {
				if it.ID == genErr.ID {
					foundErr = true
					break
				}
			}
			if !foundErr {
				t.Fatalf("expected generation error item %q to remain in folded output, got %+v", genErr.ID, folded)
			}
		})
	}
}

func TestAtomicInteractionAnswerSilentFinishFoldingAndBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 21, 11, 20, 0, 0, time.UTC)
	opening := proto.Item{
		ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, TS: base,
		Source: &proto.MessageSource{Kind: proto.SourceSupervision},
		Text:   "<persona-supervision level=\"triage\" />\nrouted card approval",
	}
	answerUse := proto.Item{
		ID: "call1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: base.Add(time.Second),
		ToolName:  "mcp__persona__interaction_answer",
		ToolUseID: "ia-1",
		ToolInput: json.RawMessage(`{"interaction_id":"ix1","allow":true,"reason":"safe test","finish_silent":true}`),
	}
	genErr := proto.Item{
		ID: "err1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: base.Add(3 * time.Second),
		IsError: true,
		Text:    "API Error: response encountered a generation error",
	}

	t.Run("valid silent receipt folds trailing generation error and satisfies turn resume", func(t *testing.T) {
		items := []proto.Item{
			opening,
			answerUse,
			{
				ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
				ToolUseID: "ia-1",
				Text:      `{"hint":"Output one short closing sentence.","level":"triage","result":"Allowed.","summary":"Approved safe test.","visibility":"silent"}`,
			},
			genErr,
		}
		if !CompletedSilentSupervisionRound(items) {
			t.Fatalf("CompletedSilentSupervisionRound = false, want true")
		}
		folded := FoldBackground(items, BackgroundFoldOptions{})
		if len(folded) != 1 || folded[0].Kind != proto.KindFold {
			t.Fatalf("expected atomic silent round to fold, got %+v", folded)
		}
		// FoldWork preserves the silent receipt pair so partial replays keep the disposition.
		workFolded := FoldWork(items[:3])
		foundRes := false
		for _, it := range workFolded {
			if it.ID == "res1" {
				foundRes = true
			}
		}
		if !foundRes {
			t.Fatalf("expected FoldWork to preserve atomic silent receipt pair, got %+v", workFolded)
		}
	})

	t.Run("promoted, noop, finish_error, and plain-text receipts stay fail-visible", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			receipt string
			isErr   bool
		}{
			{"promoted", `{"downgraded":true,"level":"user","noop":true,"result":"Allowed.","summary":"Approved.","visibility":"user"}`, false},
			{"noop", `{"message":"not active","noop":true,"ok":true,"result":"Allowed."}`, false},
			{"finish_error", `{"finish_error":"hold expired","noop":true,"ok":true,"result":"Allowed."}`, false},
			{"plain_text", `Allowed; delivered.`, false},
			{"tool_error", `permission denied`, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				items := []proto.Item{
					opening,
					answerUse,
					{
						ID: "res1", Seq: 3, Role: "user", Kind: proto.KindToolResult, TS: base.Add(2 * time.Second),
						ToolUseID: "ia-1",
						IsError:   tc.isErr,
						Text:      tc.receipt,
					},
					genErr,
				}
				if CompletedSilentSupervisionRound(items) {
					t.Fatalf("%s must not qualify as CompletedSilentSupervisionRound", tc.name)
				}
				folded := FoldBackground(items, BackgroundFoldOptions{})
				if len(folded) == 1 && folded[0].Kind == proto.KindFold {
					t.Fatalf("%s must stay visible, got folded %+v", tc.name, folded)
				}
			})
		}
	})
}
