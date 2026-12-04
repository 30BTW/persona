package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTimelineHighlightsSharedFixtures(t *testing.T) {
	path := filepath.Join("..", "..", "..", "spec", "fixtures", "timeline-highlights", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var doc struct {
		Version int `json:"version"`
		Cases   []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Input       struct {
				Items             []proto.Item `json:"items"`
				PendingToolUseIDs []string     `json:"pending_tool_use_ids"`
				StarredItemIDs    []string     `json:"starred_item_ids"`
			} `json:"input"`
			Expected struct {
				Inputs []proto.UserInputPosition `json:"inputs"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal fixtures: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no fixture cases")
	}
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := UserInputPositionsWithHighlights(tc.Input.Items, true, tc.Input.PendingToolUseIDs, tc.Input.StarredItemIDs)
			if !reflect.DeepEqual(got, tc.Expected.Inputs) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(tc.Expected.Inputs)
				t.Fatalf("%s:\ngot:  %s\nwant: %s", tc.Description, gotJSON, wantJSON)
			}
		})
	}
}

func TestBotmuxTriggerAndBotExcludedFromPlainUserInputs(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "My own question"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "My own answer"},
		{ID: "t1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Trigger", Botmux: &proto.Botmux{Kind: proto.BotmuxTrigger, Text: "Trigger"}},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Trigger answer"},
		{ID: "b1#0", Seq: 5, Role: "user", Kind: proto.KindText, Text: "Bot alert", Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderBot, Text: "Bot alert"}},
		{ID: "a3#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Bot answer"},
		{ID: "h1#0", Seq: 7, Role: "user", Kind: proto.KindText, Text: "Human message", Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser, Text: "Human message"}},
		{ID: "a4#0", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Human answer"},
	}
	got := UserInputPositions(items)
	want := []proto.UserInputPosition{
		{ID: "u1#0", Seq: 1, Preview: "My own question", Answer: "My own answer"},
		{ID: "h1#0", Seq: 7, Preview: "Human message", Answer: "Human answer"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("UserInputPositions:\ngot:  %+v\nwant: %+v", got, want)
	}
	var compact CompactInputIndex
	compact.Add(items)
	idx := compact.Index("h1")
	wantCompact := []proto.UserInputPosition{{ID: "u1#0", Seq: 1}, {ID: "h1#0", Seq: 7}}
	if idx.Total != 2 || !reflect.DeepEqual(idx.Inputs, wantCompact) {
		t.Fatalf("CompactInputIndex: got %+v, want %+v", idx.Inputs, wantCompact)
	}
}

func TestCompactUserInputsWithHighlightsColdParityAndNoPageBackfill(t *testing.T) {
	old := windowBytes
	windowBytes = 1200
	t.Cleanup(func() { windowBytes = old })

	path := filepath.Join(t.TempDir(), "cold-highlights.jsonl")
	var rows strings.Builder
	pad := strings.Repeat("background-body-padding-", 12)
	for i := 1; i <= 20; i++ {
		uid := fmt.Sprintf("u-%02d", i)
		aid := fmt.Sprintf("a-%02d", i)
		fmt.Fprintf(&rows, `{"type":"user","uuid":%q,"message":{"role":"user","content":"Question %02d"}}`+"\n", uid, i)
		switch i {
		case 2:
			// Cold edit -> delivered + changed_files=1
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"edit_2","name":"Edit","input":{"file_path":"/repo/file2.go","old_string":"a","new_string":"b"}},{"type":"text","text":"Edited file 2 %s"}]}}`+"\n", aid, uid, pad)
			fmt.Fprintf(&rows, `{"type":"user","uuid":"r-02","parentUuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"edit_2","content":"ok"}]}}`+"\n", aid)
		case 4:
			// Cold API error -> error
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 500 %s"}]}}`+"\n", aid, uid, pad)
		case 6:
			// Cold failing tool_result followed by success -> must NOT mark error
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"bash_6","name":"Bash","input":{"command":"go test"}}]}}`+"\n", aid, uid)
			fmt.Fprintf(&rows, `{"type":"user","uuid":"r-06","parentUuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"bash_6","is_error":true,"content":"failed %s"}]}}`+"\n", aid, pad)
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":"a-06b","parentUuid":"r-06","message":{"role":"assistant","content":[{"type":"text","text":"Recovered %s"}]}}`+"\n", pad)
		case 19:
			// Warm AskUserQuestion decision
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"ask_19","name":"AskUserQuestion","input":{"questions":[]}}]}}`+"\n", aid, uid)
			fmt.Fprintf(&rows, `{"type":"user","uuid":"r-19","parentUuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"ask_19","content":"{\"answers\":{\"q\":\"yes\"}}"}]}}`+"\n", aid)
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":"a-19b","parentUuid":"r-19","message":{"role":"assistant","content":[{"type":"text","text":"Done %s"}]}}`+"\n", pad)
		default:
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"text","text":"Answer %02d %s"}]}}`+"\n", aid, uid, i, pad)
		}
	}
	if err := os.WriteFile(path, []byte(rows.String()), 0600); err != nil {
		t.Fatal(err)
	}

	fCold := NewFile(path)
	if _, err := fCold.Refresh(); err != nil || fCold.base == 0 {
		t.Fatalf("expected cold file with base > 0, got base=%d err=%v", fCold.base, err)
	}
	coldBase := fCold.base

	starred := []string{"a-02#1"}
	gotCold, err := fCold.CompactUserInputsWithHighlights(t.Context(), 0, nil, starred)
	if err != nil {
		t.Fatalf("CompactUserInputsWithHighlights: %v", err)
	}
	if fCold.base != coldBase {
		t.Fatalf("cold highlight scan backfilled page cache: base %d -> %d", coldBase, fCold.base)
	}

	// Compare against full warm scan on an independent File.
	fWarm := NewFile(path)
	if _, err := fWarm.Refresh(); err != nil {
		t.Fatal(err)
	}
	gotFull, err := fWarm.UserInputsWithHighlights(t.Context(), 0, nil, starred)
	if err != nil {
		t.Fatalf("UserInputsWithHighlights: %v", err)
	}
	if gotCold.Total != gotFull.Total || gotCold.Total != 20 {
		t.Fatalf("total mismatch: cold=%d full=%d", gotCold.Total, gotFull.Total)
	}
	for i := range gotFull.Inputs {
		want := gotFull.Inputs[i].WithoutExcerpts()
		if !gotCold.Inputs[i].Equal(want) {
			t.Fatalf("position %d mismatch:\ncold: %+v\nwarm: %+v", i, gotCold.Inputs[i], want)
		}
	}
	// Spot-check specific turns:
	// Turn 2 edited a file (must NOT mark delivered or changed_files), but its assistant reply a-02#1 is starred.
	if !reflect.DeepEqual(gotCold.Inputs[1].Marks, []string{proto.MarkStarred}) || gotCold.Inputs[1].ChangedFiles != 0 {
		t.Fatalf("turn 2 marks=%v changed=%d", gotCold.Inputs[1].Marks, gotCold.Inputs[1].ChangedFiles)
	}
	// Turn 4 hit an API error (process noise; must NOT mark error).
	if len(gotCold.Inputs[3].Marks) != 0 {
		t.Fatalf("turn 4 API error must not mark turn: %v", gotCold.Inputs[3].Marks)
	}
	// Turn 6 had a failing tool_result (must NOT mark error).
	if len(gotCold.Inputs[5].Marks) != 0 {
		t.Fatalf("turn 6 tool_result error must not mark turn: %v", gotCold.Inputs[5].Marks)
	}
	// Turn 19 resolved an AskUserQuestion decision card.
	if !reflect.DeepEqual(gotCold.Inputs[18].Marks, []string{proto.MarkDecision}) {
		t.Fatalf("turn 19 marks=%v", gotCold.Inputs[18].Marks)
	}
}

func TestInputPreviewsWithHighlightsSupportsNonUserTurns(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Ordinary question"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Ordinary answer"},
		{ID: "sup#0", Seq: 3, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Release review"}, Text: "Verify release"},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Release accepted with PR #99."},
	}
	refs := []proto.UserInputRef{{ID: "sup#0", Seq: 3}}

	// Without highlights: automated positions remain omitted.
	plain := UserInputPreviewsFor(items, refs)
	if len(plain) != 0 {
		t.Fatalf("plain previews included non-user turn: %+v", plain)
	}
	// With highlights: explicitly requested non-user turn returns title + answer excerpt.
	hi := UserInputPreviewsForWithHighlights(items, refs)
	want := []proto.UserInputPosition{{ID: "sup#0", Seq: 3, Preview: "Release review", Answer: "Release accepted with PR #99."}}
	if !reflect.DeepEqual(hi, want) {
		t.Fatalf("highlighted previews:\ngot:  %+v\nwant: %+v", hi, want)
	}
}

func TestTranscriptTimelineHighlightsOwnerOnlyDecisions(t *testing.T) {
	cases := []struct {
		name     string
		toolName string
		result   proto.Item
		want     bool
	}{
		{
			name:     "ask_user_owner_plain_text",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user answered:\n- Scope → Phase 1\n"},
			want:     true,
		},
		{
			name:     "ask_user_owner_prefixed_server",
			toolName: "mcp__persona_hub__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user answered:\n- Scope → Phase 1\n"},
			want:     true,
		},
		{
			name:     "ask_user_owner_json",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"answers":{"Scope":"Phase 1"}}`},
			want:     true,
		},
		{
			name:     "ask_user_supervisor_plain_text",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The designated supervisor answered as the assistant:\n- Scope → Phase 1\n"},
			want:     false,
		},
		{
			name:     "ask_user_assistant_json",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"answers":{"Scope":"Phase 1"},"answered_by":"assistant"}`},
			want:     false,
		},
		{
			name:     "ask_user_defaulted_plain_text",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "Nobody answered by the deadline (10:00). You said this can be undone, so your recommended options were taken by default."},
			want:     false,
		},
		{
			name:     "ask_user_defaulted_json",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"answers":{"Scope":"Phase 1"},"answered_by":"default"}`},
			want:     false,
		},
		{
			name:     "ask_user_wait_false",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The question is on the user's phone as a card (interaction ix_1), and this call did not wait for the answer."},
			want:     false,
		},
		{
			name:     "ask_user_released",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "While this question waited for the user, a message came in, so the question no longer holds this turn."},
			want:     false,
		},
		{
			name:     "ask_user_user_spoke",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user did not pick an option: they wrote a new message in this conversation instead."},
			want:     false,
		},
		{
			name:     "ask_user_moved_to_todo",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "Nobody answered within the wait, so the question is now to-do todo_1."},
			want:     false,
		},
		{
			name:     "ask_user_dismissed",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user did not answer (dismissed or timed out)."},
			want:     false,
		},
		{
			name:     "task_plan_auto_start_never_decision",
			toolName: "mcp__persona__task_plan",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "Queued 1 task(s) for dispatch without asking (plan plan_1)."},
			want:     false,
		},
		{
			name:     "AskUserQuestion_owner",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="Fast"`},
			want:     true,
		},
		{
			name:     "AskUserQuestion_assistant_en",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The assistant answered your questions for me under my rules (reason: standing rule)."},
			want:     false,
		},
		{
			name:     "AskUserQuestion_assistant_zh",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "关于你上面的问题，助手按我的规则先替我答了（理由：规则），我之后可能改答："}, // i18n-ignore: matches agents/answer.md assistant-answered header
			want:     false,
		},
		{
			name:     "AskUserQuestion_assistant_ja",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "上の質問には、アシスタントが私のルールに従って先に回答しました（理由：ルール）。"}, // i18n-ignore: matches agents/answer.md assistant-answered header
			want:     false,
		},
		{
			name:     "AskUserQuestion_timeout_en",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="(From Persona) Nobody answered this question within 30 minutes. Do not wait for an answer: go on with your best judgment, and state the assumption you made when you report."`},
			want:     false,
		},
		{
			name:     "AskUserQuestion_timeout_zh",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="（Persona 转告）这个问题 30 分钟内没有人回答。不要再等回答：按你自己的最佳判断接着做，汇报时说明你做了什么假设。"`}, // i18n-ignore: matches agents/question_timed_out.md
			want:     false,
		},
		{
			name:     "AskUserQuestion_timeout_ja",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="（Personaより）この質問には30分以内に誰も回答しませんでした。回答を待たないでください。"`}, // i18n-ignore: matches agents/question_timed_out.md
			want:     false,
		},
		{
			name:     "ExitPlanMode_owner",
			toolName: "ExitPlanMode",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"approve":true}`},
			want:     true,
		},
		{
			name:     "ExitPlanMode_cancelled",
			toolName: "ExitPlanMode",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"cancel":true}`},
			want:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsOwnerAnsweredDecisionToolResult(tc.toolName, tc.result); got != tc.want {
				t.Fatalf("IsOwnerAnsweredDecisionToolResult(%q, %q) = %t, want %t", tc.toolName, tc.result.Text, got, tc.want)
			}
		})
	}
}
