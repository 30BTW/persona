package textfmt

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTranscriptReadModesFinalOnlyAndSummary(t *testing.T) {
	items := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Old task prompt"},
		{ID: "t1", Role: "assistant", Kind: proto.KindThinking, Text: "Thinking step 1 that should not appear in compact modes"},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Intermediate narration"},
		{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Ship PR #42 and verify tests"},
		{ID: "t2", Role: "assistant", Kind: proto.KindThinking, Text: "Running tests now..."},
		{ID: "tc1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test ./..."}`)},
		{ID: "tr1", Role: "assistant", Kind: proto.KindToolResult, IsError: true, Text: "FAIL internal/foo: timeout"},
		{ID: "tc2", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test ./internal/foo"}`)},
		{ID: "tr2", Role: "assistant", Kind: proto.KindToolResult, Text: "ok"},
		{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "All checks passed. PR: https://example.com/pull/42"},
	}
	linkFn := func(id string) string { return "https://hub.example/s/box/s1?at=" + id }

	finalOut := FormatTranscriptRead("Worker on box (idle)", items, false, 0, TranscriptModeFinalOnly, linkFn, nil)
	for _, want := range []string{
		"Worker on box (idle)",
		"Agent (https://hub.example/s/box/s1?at=a2): All checks passed. PR: https://example.com/pull/42",
	} {
		if !strings.Contains(finalOut, want) {
			t.Fatalf("final_only missing %q:\n%s", want, finalOut)
		}
	}
	for _, unwanted := range []string{"Thinking step 1", "Running tests now", "Intermediate narration", "Old task prompt", "Ship PR #42", "→ Bash"} {
		if strings.Contains(finalOut, unwanted) {
			t.Fatalf("final_only leaked %q:\n%s", unwanted, finalOut)
		}
	}

	summaryOut := FormatTranscriptRead("Worker on box (idle)", items, false, 0, TranscriptModeSummary, linkFn, nil)
	for _, want := range []string{
		"[summary: 2 user, 2 assistant, 2 tool calls, 1 failed]",
		"User (https://hub.example/s/box/s1?at=u2): Ship PR #42 and verify tests",
		"✗ FAIL internal/foo: timeout",
		"Agent (https://hub.example/s/box/s1?at=a2): All checks passed. PR: https://example.com/pull/42",
	} {
		if !strings.Contains(summaryOut, want) {
			t.Fatalf("summary missing %q:\n%s", want, summaryOut)
		}
	}
	for _, unwanted := range []string{"Thinking step 1", "Running tests now", "Intermediate narration", "Old task prompt"} {
		if strings.Contains(summaryOut, unwanted) {
			t.Fatalf("summary leaked %q:\n%s", unwanted, summaryOut)
		}
	}

	// No assistant reply yet: surface tool error instead of blank output.
	noReply := FormatTranscriptRead("Worker", items[3:7], false, 0, TranscriptModeFinalOnly, nil, nil)
	if !strings.Contains(noReply, "[1 tool call, 1 failed; no assistant reply yet]") || !strings.Contains(noReply, "✗ FAIL internal/foo: timeout") {
		t.Fatalf("final_only without reply unexpected:\n%s", noReply)
	}

	if _, err := NormalizeTranscriptMode("bogus"); err == nil {
		t.Fatal("expected error for invalid mode")
	}
}

func TestShapeHeadTailPreservesHeadTailAndMiddleErrors(t *testing.T) {
	head := "HEADER: tool-run-123\nstatus: running\n"
	middle := strings.Repeat("ordinary verbose log line 0123456789\n", 400) +
		"ERROR: database connection refused on step 201\n" +
		"exit status 1\n" +
		strings.Repeat("more verbose output line 9876543210\n", 400)
	tail := "FINAL CONCLUSION: fixed and verified\nPR: https://example.com/pull/99\n"
	full := head + middle + tail

	shaped := ShapeHeadTail(full, 4096, "test_tool")
	if len(shaped) > 4096 || !utf8.ValidString(shaped) {
		t.Fatalf("shaped exceeded budget or invalid UTF-8: len=%d valid=%v", len(shaped), utf8.ValidString(shaped))
	}
	for _, want := range []string{
		"HEADER: tool-run-123",
		"test_tool truncated: kept head+tail",
		"ERROR: database connection refused on step 201",
		"exit status 1",
		"FINAL CONCLUSION: fixed and verified",
		"PR: https://example.com/pull/99",
	} {
		if !strings.Contains(shaped, want) {
			t.Fatalf("shaped missing %q:\n%s", want, shaped)
		}
	}

	// Small text passes through untouched.
	if got := ShapeHeadTail("short\n", 4096, "test_tool"); got != "short\n" {
		t.Fatalf("short text modified: %q", got)
	}

	// Multibyte UTF-8 text never produces invalid UTF-8.
	cjk := strings.Repeat("中文日志行内容测试🚀\n", 800) + "结论：全部完成 ✅\n"
	shapedCJK := ShapeHeadTail(cjk, 2048, "cjk_tool")
	if len(shapedCJK) > 2048 || !utf8.ValidString(shapedCJK) || !strings.Contains(shapedCJK, "结论：全部完成 ✅") {
		t.Fatalf("CJK shaped failed: len=%d valid=%v tail=%q", len(shapedCJK), utf8.ValidString(shapedCJK), shapedCJK[max(0, len(shapedCJK)-120):])
	}
}

func TestFormatAgentsListPageHeadTailAndFooterPreservation(t *testing.T) {
	var rows []string
	for i := 0; i < 40; i++ {
		rows = append(rows, "- [working] Agent "+strings.Repeat("x", 180)+" · machine=box session_id=s-"+string(rune('a'+(i%26)))+strings.Repeat("0", 8)+"\n    最后说：progress line\n")
	}
	rows[len(rows)-1] = "- [idle] Last Agent · machine=box session_id=last-session-99\n    最后说：final conclusion\n"
	footer := "(offline machines: old-mac)\n(launcher health: box/claude ok)\n"

	// Oversized list is bounded below 4000 bytes, keeps head, tail row, pagination offset, and footer.
	got := FormatAgentsListPage(rows, footer, 60, 0, 4000)
	if len(got) > 4000 || !utf8.ValidString(got) {
		t.Fatalf("agents list page exceeded cap: len=%d valid=%v", len(got), utf8.ValidString(got))
	}
	for _, want := range []string{"of 40 agents", "pass offset=", "last-session-99", "(offline machines: old-mac)", "(launcher health: box/claude ok)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("agents list page missing %q:\n%s", want, got)
		}
	}

	// Explicit offset paging works and keeps footer.
	page2 := FormatAgentsListPage(rows, footer, 5, 10, 9000)
	if !strings.Contains(page2, "showing 11-15 of 40 agents") || !strings.Contains(page2, "pass offset=15") || !strings.Contains(page2, "(offline machines: old-mac)") {
		t.Fatalf("offset page unexpected:\n%s", page2)
	}

	// Small list is returned byte-for-byte unchanged.
	small := FormatAgentsListPage(rows[:2], footer, 60, 0, 9000)
	if small != rows[0]+rows[1]+footer {
		t.Fatalf("small list was modified:\n%s", small)
	}
}
