package botcard

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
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

func TestCotToolResultEnforcesDoubleJSONByteCeiling(t *testing.T) {
	t.Run("short output preserved verbatim", func(t *testing.T) {
		want := "fmt.Println(\"<ok>&\\n\")\n"
		ev := CotToolResultWithLanguage("tu-short", want, true, "go")
		if len(ev.Content) > cotMaxEventBytes {
			t.Fatalf("short event exceeded ceiling: %d", len(ev.Content))
		}
		var envelope struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(ev.Content), &envelope); err != nil {
			t.Fatalf("invalid outer JSON: %v", err)
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(envelope.Content), &payload); err != nil {
			t.Fatalf("invalid inner JSON: %v", err)
		}
		if payload["code"] != want || payload["language"] != "go" {
			t.Fatalf("short payload = %v, want code=%q language=go", payload, want)
		}
	})

	cases := []struct {
		name       string
		output     string
		code       bool
		lang       string
		wantType   string
		wantField  string
		wantSuffix string
	}{
		{
			name:       "cjk 1500 runes",
			output:     strings.Repeat("汉", 1500),
			code:       true,
			lang:       "go",
			wantType:   "code",
			wantField:  "code",
			wantSuffix: "\n…",
		},
		{
			name:       "heavy json and html escapes",
			output:     strings.Repeat(`<tag attr="1">&`+"\n", 1500),
			code:       true,
			lang:       "html",
			wantType:   "code",
			wantField:  "code",
			wantSuffix: "\n…",
		},
		{
			name:       "emoji 4-byte boundary offset 0",
			output:     strings.Repeat("🚀", 1500),
			code:       true,
			lang:       "plaintext",
			wantType:   "code",
			wantField:  "code",
			wantSuffix: "\n…",
		},
		{
			name:       "emoji 4-byte boundary offset 1",
			output:     "a" + strings.Repeat("🚀", 1500),
			code:       true,
			lang:       "plaintext",
			wantType:   "code",
			wantField:  "code",
			wantSuffix: "\n…",
		},
		{
			name:       "emoji 4-byte boundary offset 2",
			output:     "aa" + strings.Repeat("🚀", 1500),
			code:       true,
			lang:       "plaintext",
			wantType:   "code",
			wantField:  "code",
			wantSuffix: "\n…",
		},
		{
			name:       "emoji 4-byte boundary offset 3",
			output:     "aaa" + strings.Repeat("🚀", 1500),
			code:       true,
			lang:       "plaintext",
			wantType:   "code",
			wantField:  "code",
			wantSuffix: "\n…",
		},
		{
			name:       "text mode overlong cjk",
			output:     strings.Repeat("字", 1500),
			code:       false,
			lang:       "",
			wantType:   "text",
			wantField:  "text",
			wantSuffix: "…",
		},
		{
			name:       "invalid utf8 bytes",
			output:     strings.Repeat("a\xff", 3000),
			code:       true,
			lang:       "bash",
			wantType:   "code",
			wantField:  "code",
			wantSuffix: "\n…",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := CotToolResultWithLanguage("tu-limit", tc.output, tc.code, tc.lang)
			if ev.Type != "TOOL_CALL_RESULT" {
				t.Fatalf("event type = %q, want TOOL_CALL_RESULT", ev.Type)
			}
			if len(ev.Content) > cotMaxEventBytes {
				t.Fatalf("outer event content = %d bytes, exceeds %d", len(ev.Content), cotMaxEventBytes)
			}
			if !utf8.ValidString(ev.Content) {
				t.Fatalf("outer event content is not valid UTF-8")
			}
			var envelope struct {
				MessageID  string `json:"messageId"`
				ToolCallID string `json:"toolCallId"`
				Role       string `json:"role"`
				Content    string `json:"content"`
			}
			if err := json.Unmarshal([]byte(ev.Content), &envelope); err != nil {
				t.Fatalf("invalid outer JSON: %v", err)
			}
			if envelope.MessageID != "tr-tu-limit" || envelope.ToolCallID != "tu-limit" || envelope.Role != "tool" {
				t.Fatalf("unexpected envelope metadata: %+v", envelope)
			}
			if len(envelope.Content) > cotMaxEventBytes {
				t.Fatalf("inner content = %d bytes, exceeds %d", len(envelope.Content), cotMaxEventBytes)
			}
			var payload map[string]string
			if err := json.Unmarshal([]byte(envelope.Content), &payload); err != nil {
				t.Fatalf("invalid inner JSON: %v", err)
			}
			if payload["type"] != tc.wantType {
				t.Fatalf("payload type = %q, want %q", payload["type"], tc.wantType)
			}
			text := payload[tc.wantField]
			if !utf8.ValidString(text) {
				t.Fatalf("decoded %s is not valid UTF-8", tc.wantField)
			}
			if !strings.HasSuffix(text, tc.wantSuffix) {
				t.Fatalf("decoded %s does not end with %q", tc.wantField, tc.wantSuffix)
			}
			if len(text) <= len(tc.wantSuffix) {
				t.Fatalf("decoded %s unexpectedly dropped all content: %q", tc.wantField, text)
			}
		})
	}
}

func TestCotToolCallCapsOverlongTitle(t *testing.T) {
	t.Run("short title preserved verbatim", func(t *testing.T) {
		events := CotToolCall("tu1", "p1", "Bash", "Run · ls -la", "bash")
		if len(events) != 2 || events[0].Type != "TOOL_CALL_START" || events[1].Type != "TOOL_CALL_END" {
			t.Fatalf("events = %v", events)
		}
		var start map[string]string
		if err := json.Unmarshal([]byte(events[0].Content), &start); err != nil {
			t.Fatalf("invalid TOOL_CALL_START JSON: %v", err)
		}
		if start["title"] != "Run · ls -la" {
			t.Fatalf("title = %q, want verbatim", start["title"])
		}
	})

	for _, tc := range []struct {
		name  string
		title string
	}{
		{"cjk title", strings.Repeat("读", 2000)},
		{"escaped title", strings.Repeat(`<cmd arg="1">&`+"\n", 800)},
		{"emoji title", "a" + strings.Repeat("🔧", 1500)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := CotToolCall("tu1", "p1", "Bash", tc.title, "bash")
			if len(events) != 2 || events[0].Type != "TOOL_CALL_START" || events[1].Type != "TOOL_CALL_END" {
				t.Fatalf("unexpected events: %v", events)
			}
			if len(events[0].Content) > cotMaxEventBytes {
				t.Fatalf("TOOL_CALL_START content = %d bytes, exceeds %d", len(events[0].Content), cotMaxEventBytes)
			}
			if !utf8.ValidString(events[0].Content) {
				t.Fatalf("TOOL_CALL_START content is not valid UTF-8")
			}
			var start map[string]string
			if err := json.Unmarshal([]byte(events[0].Content), &start); err != nil {
				t.Fatalf("invalid TOOL_CALL_START JSON: %v", err)
			}
			if start["toolCallId"] != "tu1" || start["parentMessageId"] != "p1" || start["toolCallName"] != "Bash" || start["icon"] != "bash" {
				t.Fatalf("unexpected TOOL_CALL_START fields: %v", start)
			}
			if !utf8.ValidString(start["title"]) {
				t.Fatalf("truncated title is not valid UTF-8")
			}
			if !strings.HasSuffix(start["title"], "…") {
				t.Fatalf("truncated title does not end with ellipsis")
			}
			if len(start["title"]) <= len("…") {
				t.Fatalf("truncated title dropped all content: %q", start["title"])
			}
			if events[1].Timestamp <= events[0].Timestamp {
				t.Fatalf("TOOL_CALL_END timestamp %d not strictly greater than START %d", events[1].Timestamp, events[0].Timestamp)
			}
		})
	}
}

func TestCotEventTimestampsStrictlyMonotonic(t *testing.T) {
	t.Run("sequential burst", func(t *testing.T) {
		var events []CotEvent
		for i := 0; i < 40; i++ {
			events = append(events, CotStart("c1", "run1", "p1")...)
			events = append(events, CotToolCall("tu1", "p1", "Bash", "ls", "bash")...)
			events = append(events, CotToolResult("tu1", "ok", true))
		}
		for i, ev := range events {
			if ev.Timestamp <= 0 {
				t.Fatalf("event %d has non-positive timestamp %d", i, ev.Timestamp)
			}
			if i > 0 && ev.Timestamp <= events[i-1].Timestamp {
				t.Fatalf("event %d timestamp %d <= previous %d", i, ev.Timestamp, events[i-1].Timestamp)
			}
		}
	})

	t.Run("concurrent burst", func(t *testing.T) {
		const workers = 8
		const perWorker = 100
		results := make([][]int64, workers)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func(idx int) {
				defer wg.Done()
				seq := make([]int64, perWorker)
				for i := 0; i < perWorker; i++ {
					seq[i] = CotToolResult("tu", "ok", false).Timestamp
				}
				results[idx] = seq
			}(w)
		}
		wg.Wait()

		seen := make(map[int64]struct{}, workers*perWorker)
		for w, seq := range results {
			for i, ts := range seq {
				if ts <= 0 {
					t.Fatalf("worker %d event %d has non-positive timestamp %d", w, i, ts)
				}
				if i > 0 && ts <= seq[i-1] {
					t.Fatalf("worker %d event %d timestamp %d <= previous %d", w, i, ts, seq[i-1])
				}
				if _, dup := seen[ts]; dup {
					t.Fatalf("duplicate timestamp %d across concurrent workers", ts)
				}
				seen[ts] = struct{}{}
			}
		}
		if len(seen) != workers*perWorker {
			t.Fatalf("got %d unique timestamps, want %d", len(seen), workers*perWorker)
		}
	})
}
