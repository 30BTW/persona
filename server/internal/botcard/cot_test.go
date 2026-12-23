package botcard

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// The answer's text goes in before the run is finished, so Feishu shows it as the run's own text.
func TestCotFinishWithAnswerOrdersTextBeforeRunFinished(t *testing.T) {
	events := CotFinishWithAnswer("c1", "run1", "p-last", "a-1", "the answer")
	var types []string
	var messageID string
	for _, e := range events {
		types = append(types, e.Type)
		var body map[string]string
		_ = json.Unmarshal([]byte(e.Content), &body)
		switch e.Type {
		case "TEXT_MESSAGE_START":
			if body["role"] != "assistant" {
				t.Fatalf("START role = %q", body["role"])
			}
			messageID = body["messageId"]
		case "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END":
			if body["messageId"] != messageID {
				t.Fatalf("%s message id %q, START had %q", e.Type, body["messageId"], messageID)
			}
		case "RUN_FINISHED":
			if body["status"] != "done" || body["threadId"] != "c1" || body["runId"] != "run1" {
				t.Fatalf("RUN_FINISHED = %v", body)
			}
		}
	}
	want := "REASONING_END TEXT_MESSAGE_START TEXT_MESSAGE_CONTENT TEXT_MESSAGE_END RUN_FINISHED"
	if strings.Join(types, " ") != want {
		t.Fatalf("events %v, want %s", types, want)
	}
	if messageID != "a-1" {
		t.Fatalf("message id %q", messageID)
	}
}

// Long answers are split on UTF-8 rune boundaries so every TEXT_MESSAGE_CONTENT event stays within Feishu's 4096-byte
// single-event limit (including multi-byte CJK, 4-byte emoji, and JSON-escaped characters), and empty text sends nothing.
func TestCotTextSplitsLongAnswersOnRuneBoundaries(t *testing.T) {
	if CotText("a-1", "") != nil {
		t.Fatal("an empty answer still produced events")
	}
	for _, tc := range []struct {
		name string
		text string
	}{
		{"cjk", strings.Repeat("答", 4001)},
		{"emoji", strings.Repeat("🚀", 2500)},
		{"json escaped", strings.Repeat(`<tag attr="1">&`+"\n", 500)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := CotText("a-1", tc.text)
			var got strings.Builder
			contents := 0
			for _, e := range events {
				if e.Type != "TEXT_MESSAGE_CONTENT" {
					continue
				}
				if len(e.Content) > cotMaxEventBytes {
					t.Fatalf("event content exceeds %d bytes: %d", cotMaxEventBytes, len(e.Content))
				}
				var body map[string]string
				if err := json.Unmarshal([]byte(e.Content), &body); err != nil {
					t.Fatalf("invalid event JSON: %v", err)
				}
				delta := body["delta"]
				if !utf8.ValidString(delta) {
					t.Fatalf("delta split a UTF-8 rune")
				}
				got.WriteString(delta)
				contents++
			}
			if contents < 2 || got.String() != tc.text {
				t.Fatalf("%d content events, joined equal %v", contents, got.String() == tc.text)
			}
		})
	}
}

// CotParagraph chunks long reasoning blocks on UTF-8 rune boundaries within Feishu's 4096-byte single-event limit.
func TestCotParagraphChunksWithinSingleEventCeiling(t *testing.T) {
	empty := CotParagraph("p-0", "")
	if len(empty) != 3 || empty[0].Type != "REASONING_MESSAGE_START" || empty[1].Type != "REASONING_MESSAGE_CONTENT" || empty[2].Type != "REASONING_MESSAGE_END" {
		t.Fatalf("empty paragraph events = %v", empty)
	}

	text := strings.Repeat("思考🚀<>&\"\\\n", 700)
	events := CotParagraph("p-long", text)
	if events[0].Type != "REASONING_MESSAGE_START" || events[len(events)-1].Type != "REASONING_MESSAGE_END" {
		t.Fatalf("unexpected wrapper events: first=%s last=%s", events[0].Type, events[len(events)-1].Type)
	}
	var got strings.Builder
	contents := 0
	for _, e := range events[1 : len(events)-1] {
		if e.Type != "REASONING_MESSAGE_CONTENT" {
			t.Fatalf("unexpected inner event %s", e.Type)
		}
		if len(e.Content) > cotMaxEventBytes {
			t.Fatalf("reasoning content exceeds %d bytes: %d", cotMaxEventBytes, len(e.Content))
		}
		var body map[string]string
		if err := json.Unmarshal([]byte(e.Content), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !utf8.ValidString(body["delta"]) {
			t.Fatalf("reasoning delta split a UTF-8 rune")
		}
		got.WriteString(body["delta"])
		contents++
	}
	if contents < 3 || got.String() != text {
		t.Fatalf("%d content events, joined equal %v", contents, got.String() == text)
	}
}

func TestCotToolResultLanguageInferenceAndWhitelist(t *testing.T) {
	cases := []struct {
		name  string
		tool  string
		input string
		want  string
	}{
		{"bash tool", "Bash", `{"command":"ls"}`, "bash"},
		{"go file path", "Read", `{"file_path":"/repo/server/main.go"}`, "go"},
		{"tsx file path", "Edit", `{"path":"web/src/App.tsx"}`, "typescript"},
		{"js file path", "Write", `{"filepath":"scripts/run.mjs"}`, "javascript"},
		{"python file path", "Read", `{"file":"scripts/check.py"}`, "python"},
		{"rust file path", "Read", `{"target_file":"native/src/lib.rs"}`, "rust"},
		{"swift file path", "Read", `{"file_path":"apple/App.swift"}`, "swift"},
		{"json file path", "Read", `{"file_path":"package.json"}`, "json"},
		{"yaml file path", "Read", `{"file_path":".github/workflows/ci.yml"}`, "yaml"},
		{"sql file path", "Read", `{"file_path":"migrations/001.sql"}`, "sql"},
		{"markdown file path", "Read", `{"file_path":"README.md"}`, "markdown"},
		{"dockerfile", "Read", `{"file_path":"deploy/Dockerfile"}`, "dockerfile"},
		{"explicit whitelisted language", "CustomTool", `{"language":"python"}`, "python"},
		{"unrecognized language defaults to plaintext", "CustomTool", `{"language":"brainfuck","file_path":"data.unknown"}`, "plaintext"},
		{"plain tool without path", "WebSearch", `{"query":"golang"}`, "plaintext"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InferCotToolLanguage(tc.tool, json.RawMessage(tc.input)); got != tc.want {
				t.Fatalf("InferCotToolLanguage(%q, %s) = %q, want %q", tc.tool, tc.input, got, tc.want)
			}
		})
	}

	ev := CotToolResultWithLanguage("tu1", "fmt.Println(1)", true, "go")
	var envelope struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(ev.Content), &envelope); err != nil {
		t.Fatal(err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Content), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["type"] != "code" || payload["language"] != "go" || payload["code"] != "fmt.Println(1)" {
		t.Fatalf("code payload = %v", payload)
	}

	// Default CotToolResult keeps backward compatibility with plaintext language metadata.
	plain := CotToolResult("tu2", "out", true)
	_ = json.Unmarshal([]byte(plain.Content), &envelope)
	payload = nil
	_ = json.Unmarshal([]byte(envelope.Content), &payload)
	if payload["language"] != "plaintext" {
		t.Fatalf("default CotToolResult language = %q, want plaintext", payload["language"])
	}
}

func TestIsCotAlreadyTerminal(t *testing.T) {
	if !IsCotAlreadyTerminal(errors.New("feishu cot complete (230001): COT already in terminal state")) {
		t.Fatal("expected terminal state error to match")
	}
	if !IsCotAlreadyTerminal(errors.New("cot ALREADY in terminal state")) {
		t.Fatal("expected case-insensitive match")
	}
	if IsCotAlreadyTerminal(errors.New("rate limit exceeded")) || IsCotAlreadyTerminal(nil) {
		t.Fatal("unexpected positive match")
	}
}

// CotFinish stays what it was: the process ends, then the run, with the same bodies.
func TestCotFinishIsUnchanged(t *testing.T) {
	events := CotFinish("c1", "run1", "p-last")
	if len(events) != 2 || events[0].Type != "REASONING_END" || events[1].Type != "RUN_FINISHED" {
		t.Fatalf("events %v", events)
	}
	var end, finished map[string]string
	_ = json.Unmarshal([]byte(events[0].Content), &end)
	_ = json.Unmarshal([]byte(events[1].Content), &finished)
	if end["messageId"] != "p-last" {
		t.Fatalf("REASONING_END = %v", end)
	}
	if finished["threadId"] != "c1" || finished["runId"] != "run1" || finished["status"] != "done" || len(finished) != 3 {
		t.Fatalf("RUN_FINISHED = %v", finished)
	}
}
