package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTranscriptTextByteLimit(t *testing.T) {
	const prefix = "head\n\nAgent: "
	for _, tc := range []struct {
		requested, limit int
	}{
		{0, 9000}, {-1, 9000}, {1, 256}, {800, 800}, {12000, 12000}, {40000, 40000}, {50000, 40000},
	} {
		t.Run(fmt.Sprint(tc.requested), func(t *testing.T) {
			for _, size := range []int{tc.limit - 1, tc.limit, tc.limit + 1} {
				const conclusion = "\nMerged https://example.com/pull/42\n\n"
				body := strings.Repeat("a", size-len(prefix)-len(conclusion)) + strings.TrimSuffix(conclusion, "\n\n")
				items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: body}}
				got := readTranscriptText(t.Context(), "head", "", items, transcriptReadOptions{MaxBytes: tc.requested})
				if len(got) != min(size, tc.limit) || !strings.HasSuffix(got, conclusion) {
					t.Fatalf("at %d bytes, got %d bytes with conclusion=%v", size, len(got), strings.HasSuffix(got, conclusion))
				}
				if size <= tc.limit && got != prefix+body+"\n\n" {
					t.Fatal("text within the budget was modified")
				}
				if size > tc.limit && !strings.HasPrefix(got, "head\n\n… (omitted ") {
					t.Fatal("over-budget result is missing the session header or omission notice")
				}
			}
		})
	}
}

func TestTranscriptTextTruncatesAtRuneBoundary(t *testing.T) {
	const header = "head\n\n"
	const marker = "… (omitted %d earlier bytes. Increase max_bytes or use turns=1.)\n"
	earlier := strings.Repeat("x", 400)
	recent := strings.Repeat("y", 400) + "结论：完成 😀"
	for _, char := range []string{"a", "é", "界", "あ", "😀"} {
		for keepBytes := 0; keepBytes <= len(char); keepBytes++ {
			t.Run(fmt.Sprintf("%s/keep_%d_bytes", char, keepBytes), func(t *testing.T) {
				items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: earlier + char + recent}}
				omitted := len("Agent: ") + len(earlier) + len(char)
				limit := len(header) + len(fmt.Sprintf(marker, omitted)) + keepBytes + len(recent) + 2
				wantTail := recent + "\n\n"
				if keepBytes == len(char) {
					wantTail = char + wantTail
					omitted -= len(char)
				}
				got := readTranscriptText(t.Context(), "head", "", items, transcriptReadOptions{MaxBytes: limit})
				if !utf8.ValidString(got) {
					t.Fatal("truncation produced invalid UTF-8")
				}
				if want := header + fmt.Sprintf(marker, omitted) + wantTail; got != want {
					t.Fatalf("transcript did not preserve the expected complete suffix: got %q, want %q", got, want)
				}
				if len(got) > limit {
					t.Fatal("transcript exceeds the byte limit")
				}
			})
		}
	}
}

func TestTranscriptTextFiltersPrivateLinesBeforeTruncation(t *testing.T) {
	const private = "private view"
	const public = "public conclusion"
	items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: "- [用户原话] " + strings.Repeat("x", 600) + private + "\n" + public}}
	opts := transcriptReadOptions{MaxBytes: 256}
	if got := readTranscriptText(t.Context(), "head", "", items, opts); !strings.Contains(got, private) {
		t.Fatal("the fixture's private view did not fall within the retained tail")
	}
	if got := readTranscriptText(withOutwardReader(t.Context()), "head", "", items, opts); !strings.Contains(got, public) || strings.Contains(got, private) {
		t.Fatal("outward read lost the public conclusion or exposed part of the private line")
	}
}

func TestTranscriptTextFoldsToolRuns(t *testing.T) {
	items := []proto.Item{
		{Kind: proto.KindText, Role: "user", From: "Reviewer", Text: "First question"},
		{Kind: proto.KindToolUse, ToolName: "Read", ToolInput: json.RawMessage(`{"path":"main.go"}`)},
		{Kind: proto.KindToolResult, Text: "Successful output"},
		{Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test"}`)},
		{Kind: proto.KindToolResult, IsError: true, Text: "The test failed"},
		{Kind: proto.KindText, Role: "assistant", Text: "First answer"},
		{Kind: proto.KindText, Role: "user", Text: "Second question"},
		{Kind: proto.KindNotice, Text: "Compacted"},
		{Kind: proto.KindToolUse, ToolName: "Read", ToolInput: json.RawMessage(`{"path":"result.txt"}`)},
	}
	const start = "head\n\nMessage from Reviewer: First question\n\n"
	const between = "Agent: First answer\n\nUser: Second question\n\n(Compacted)\n"
	for _, tc := range []struct {
		name         string
		includeTools bool
		want         string
	}{
		{"compact", false, start + "[2 tool calls, 1 failed]\n" + between + "[1 tool call]\n"},
		{"detail", true, start + "→ Read main.go\n→ Bash go test\n  ✗ The test failed\n" + between + "→ Read result.txt\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := readTranscriptText(t.Context(), "head", "", items, transcriptReadOptions{IncludeTools: tc.includeTools}); got != tc.want {
				t.Fatalf("transcript = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadToolsApplyTranscriptOptions(t *testing.T) {
	s, hub := newQuietService(t)
	hub.setSessions("server",
		proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "side-chat", Assistant: true, Title: "Side conversation", Status: proto.StatusIdle},
	)
	hub.setSessions("box", proto.Session{SessionID: "agent-session", Title: "Worker", Status: proto.StatusIdle})
	items := []proto.Item{
		{Kind: proto.KindText, Role: "assistant", Text: strings.Repeat("older detail ", 500)},
		{Kind: proto.KindText, Role: "user", Text: "What shipped?"},
	}
	for range 80 {
		items = append(items, proto.Item{Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"` + strings.Repeat("x", 200) + `"}`)})
	}
	const conclusion = "Merged https://example.com/pull/42"
	items = append(items, proto.Item{Kind: proto.KindText, Role: "assistant", Text: strings.Repeat("detail ", 700) + "\n" + conclusion})
	hub.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": items}, nil
	})
	for _, tc := range []struct {
		name, args string
	}{
		{"agent_read", `"machine":"box","session_id":"agent-session"`},
		{"conversation_read", `"id":"side-chat"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(options string) string {
				t.Helper()
				result := s.Tool(t.Context(), ToolCall{
					MachineID: "server", SessionID: "conv1", Name: tc.name, Arguments: json.RawMessage("{" + tc.args + options + "}"),
				})
				got := resultText(result)
				if result.IsError || !strings.HasSuffix(got, conclusion+"\n\n") {
					t.Fatalf("read failed or lost the conclusion: error=%t, bytes=%d, tail=%q", result.IsError, len(got), got[max(0, len(got)-250):])
				}
				return got
			}
			if got := read(""); len(got) > 9000 || !strings.Contains(got, "[80 tool calls]") || !strings.Contains(got, "User: What shipped?") || strings.Contains(got, "→ Bash") {
				t.Fatal("default read exceeded its budget or lost the latest turn's question or tool count")
			}
			if got := read(`,"include_tools":true,"max_bytes":40000`); len(got) <= 9000 || strings.Count(got, "→ Bash") != 80 || strings.Contains(got, "omitted") {
				t.Fatal("detailed read did not retain all 80 tool calls within its larger budget")
			}
			if got := read(`,"max_bytes":600`); len(got) > 600 || !strings.Contains(got, "omitted") {
				t.Fatal("small read did not honor its byte budget and show the omission notice")
			}
			if got := read(`,"mode":"final_only"`); strings.Contains(got, "User: What shipped?") || strings.Contains(got, "[80 tool calls]") {
				t.Fatalf("final_only leaked prompt or tool count: %q", got)
			}
			if got := read(`,"mode":"summary"`); !strings.Contains(got, "[summary:") || !strings.Contains(got, "User: What shipped?") {
				t.Fatalf("summary missed metadata or latest user prompt: %q", got)
			}
		})
	}
}

func TestTranscriptTextLabelsThinkingAsProgressSummary(t *testing.T) {
	got := readTranscriptText(t.Context(), "head", "", []proto.Item{{Role: "assistant", Kind: proto.KindThinking, Text: "Summary, not verbatim"}}, transcriptReadOptions{})
	want := "head\n\n(agent, progress summary) Summary, not verbatim\n"
	if got != want {
		t.Fatalf("thinking label: got %q, want %q", got, want)
	}
}

// With the conversation's page known, each message carries its own link (?at=<item id>, #2194); without it the text
// is as before.
func TestTranscriptTextLinksEachMessage(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Role: "user", Kind: proto.KindText, Text: "修一下 CI"},
		{ID: "a2#1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash"},
		{ID: "a3#0", Role: "assistant", Kind: proto.KindText, Text: "修好了"},
	}
	got := readTranscriptText(t.Context(), "head", "https://hub.example.com/s/mac-a/b005", items, transcriptReadOptions{})
	for _, want := range []string{
		"User (https://hub.example.com/s/mac-a/b005?at=u1%230): 修一下 CI",
		"Agent (https://hub.example.com/s/mac-a/b005?at=a3%230): 修好了",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "a2%231") {
		t.Fatalf("a tool call got a link:\n%s", got)
	}
	if got := readTranscriptText(t.Context(), "head", "", items, transcriptReadOptions{}); strings.Contains(got, "?at=") || !strings.Contains(got, "User: 修一下 CI") {
		t.Fatalf("links without a page:\n%s", got)
	}
}
