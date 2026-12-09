package textfmt

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	DefaultTranscriptBytes = 9000
	MinTranscriptBytes     = 256
	MaxTranscriptBytes     = 40000

	TranscriptModeFull      = "full"
	TranscriptModeSummary   = "summary"
	TranscriptModeFinalOnly = "final_only"
)

// NormalizeTranscriptMode validates and normalizes an optional read mode.
// Empty mode defaults to TranscriptModeFull for backward compatibility.
func NormalizeTranscriptMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", TranscriptModeFull:
		return TranscriptModeFull, nil
	case TranscriptModeSummary:
		return TranscriptModeSummary, nil
	case TranscriptModeFinalOnly:
		return TranscriptModeFinalOnly, nil
	default:
		return "", fmt.Errorf("mode must be one of %s, %s, %s", TranscriptModeFull, TranscriptModeSummary, TranscriptModeFinalOnly)
	}
}

// FormatTranscriptRead renders a transcript under mode while keeping session metadata
// and the newest tail bytes within maxBytes (clamped to [MinTranscriptBytes, MaxTranscriptBytes]).
// redact, when non-nil, is applied to head and body before byte truncation.
func FormatTranscriptRead(head string, items []proto.Item, includeTools bool, maxBytes int, mode string, itemLinkFn func(id string) string, redact func(string) string) string {
	limit := maxBytes
	if limit <= 0 {
		limit = DefaultTranscriptBytes
	}
	limit = min(max(limit, MinTranscriptBytes), MaxTranscriptBytes)

	normalizedMode, err := NormalizeTranscriptMode(mode)
	if err != nil {
		normalizedMode = TranscriptModeFull
	}

	var body string
	switch normalizedMode {
	case TranscriptModeFinalOnly:
		body = renderTranscriptFinalOnly(items, itemLinkFn)
	case TranscriptModeSummary:
		body = renderTranscriptSummary(items, itemLinkFn)
	default:
		body = RenderTranscript(items, includeTools, 0, itemLinkFn)
	}

	if redact != nil {
		head, body = redact(head), redact(body)
	}
	if len(head)+2+len(body) <= limit {
		return head + "\n\n" + body
	}

	// Reserve most of the budget for the conversation even when the session title is long.
	var omittedHead int
	if end := limit / 4; len(head) > end {
		for end > 0 && !utf8.RuneStart(head[end]) {
			end--
		}
		omittedHead = len(head) - end
		head = head[:end] + "…"
	}
	head += "\n\n"
	available := limit - len(head)
	start := TranscriptTailStart(body, available)
	for {
		marker := fmt.Sprintf("… (omitted %d earlier bytes. Increase max_bytes or use turns=1.)\n", omittedHead+start)
		if len(marker)+len(body)-start <= available {
			return head + marker + body[start:]
		}
		next := TranscriptTailStart(body, available-len(marker))
		if next <= start {
			// Guard against non-progress if available is very small relative to marker.
			if len(marker) >= available {
				return head + ClipBytes(marker, available)
			}
			return head + marker + body[TranscriptTailStart(body, available-len(marker)):]
		}
		start = next
	}
}

// TranscriptTailStart returns the UTF-8 rune-aligned start index of the last limit bytes of text.
func TranscriptTailStart(text string, limit int) int {
	if limit <= 0 {
		return len(text)
	}
	start := max(0, len(text)-limit)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return start
}

func formatSpeaker(it proto.Item, itemLinkFn func(id string) string) string {
	who := "Agent"
	if it.Role == "user" {
		who = "User"
		if it.From != "" {
			who = "Message from " + it.From
		}
	}
	if itemLinkFn != nil && it.ID != "" {
		if l := itemLinkFn(it.ID); l != "" {
			who += " (" + l + ")"
		}
	}
	return who
}

func renderTranscriptFinalOnly(items []proto.Item, itemLinkFn func(id string) string) string {
	var (
		lastAssistant *proto.Item
		lastText      string
		toolCalls     int
		toolErrors    int
		lastErr       string
		hasUser       bool
	)
	for i := range items {
		it := items[i]
		switch it.Kind {
		case proto.KindText:
			if it.Role == "user" && strings.TrimSpace(it.Text) != "" {
				hasUser = true
			} else if it.Role == "assistant" {
				text := wire.AssistantCardText(it.Text)
				if strings.TrimSpace(text) != "" {
					cp := it
					lastAssistant = &cp
					lastText = text
				}
			}
		case proto.KindToolUse:
			toolCalls++
		case proto.KindToolResult:
			if it.IsError {
				toolErrors++
				if t := strings.TrimSpace(it.Text); t != "" {
					lastErr = t
				}
			}
		}
	}
	if lastAssistant != nil {
		return fmt.Sprintf("%s: %s\n\n", formatSpeaker(*lastAssistant, itemLinkFn), lastText)
	}
	var b strings.Builder
	if toolCalls > 0 {
		if toolCalls == 1 {
			b.WriteString("[1 tool call")
		} else {
			fmt.Fprintf(&b, "[%d tool calls", toolCalls)
		}
		if toolErrors > 0 {
			fmt.Fprintf(&b, ", %d failed", toolErrors)
		}
		b.WriteString("; no assistant reply yet]\n")
	} else if hasUser {
		b.WriteString("(no assistant reply yet)\n")
	} else {
		b.WriteString("(no messages)\n")
	}
	if lastErr != "" {
		fmt.Fprintf(&b, "✗ %s\n", Clip(OneLine(lastErr), 300))
	}
	return b.String()
}

func renderTranscriptSummary(items []proto.Item, itemLinkFn func(id string) string) string {
	var (
		userTurns      int
		assistantTurns int
		toolCalls      int
		toolErrors     int
		lastUser       *proto.Item
		lastAssistant  *proto.Item
		lastReplyText  string
		lastErr        string
	)
	for i := range items {
		it := items[i]
		switch it.Kind {
		case proto.KindText:
			if it.Role == "user" {
				if strings.TrimSpace(it.Text) != "" {
					userTurns++
					cp := it
					lastUser = &cp
				}
			} else if it.Role == "assistant" {
				text := wire.AssistantCardText(it.Text)
				if strings.TrimSpace(text) != "" {
					assistantTurns++
					cp := it
					lastAssistant = &cp
					lastReplyText = text
				}
			}
		case proto.KindToolUse:
			toolCalls++
		case proto.KindToolResult:
			if it.IsError {
				toolErrors++
				if t := strings.TrimSpace(it.Text); t != "" {
					lastErr = t
				}
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[summary: %d user, %d assistant, %d tool calls", userTurns, assistantTurns, toolCalls)
	if toolErrors > 0 {
		fmt.Fprintf(&b, ", %d failed", toolErrors)
	}
	b.WriteString("]\n")
	if lastUser != nil {
		fmt.Fprintf(&b, "%s: %s\n\n", formatSpeaker(*lastUser, itemLinkFn), Clip(OneLine(lastUser.Text), 300))
	}
	if lastErr != "" {
		fmt.Fprintf(&b, "✗ %s\n", Clip(OneLine(lastErr), 300))
	}
	if lastAssistant != nil {
		fmt.Fprintf(&b, "%s: %s\n\n", formatSpeaker(*lastAssistant, itemLinkFn), lastReplyText)
	} else {
		b.WriteString("(no assistant reply yet)\n")
	}
	return b.String()
}

// RenderTranscript formats transcript items in order. A zero messageRunes leaves message text intact.
// Each message links to its item when itemLinkFn returns a non-empty URL.
func RenderTranscript(items []proto.Item, includeTools bool, messageRunes int, itemLinkFn func(id string) string) string {
	var b strings.Builder
	var toolCalls, toolErrors int
	flushTools := func() {
		if toolCalls == 0 {
			return
		}
		if toolCalls == 1 {
			b.WriteString("[1 tool call")
		} else {
			fmt.Fprintf(&b, "[%d tool calls", toolCalls)
		}
		if toolErrors > 0 {
			fmt.Fprintf(&b, ", %d failed", toolErrors)
		}
		b.WriteString("]\n")
		toolCalls, toolErrors = 0, 0
	}
	for _, it := range items {
		if !includeTools {
			switch it.Kind {
			case proto.KindToolUse:
				toolCalls++
				continue
			case proto.KindToolResult:
				if !it.IsError {
					continue
				}
				if toolCalls > 0 {
					toolErrors++
					continue
				}
			}
			flushTools()
		}
		switch it.Kind {
		case proto.KindText:
			who := formatSpeaker(it, itemLinkFn)
			text := it.Text
			if it.Role == "assistant" {
				text = wire.AssistantCardText(text)
			}
			if messageRunes > 0 {
				text = Clip(text, messageRunes)
			}
			fmt.Fprintf(&b, "%s: %s\n\n", who, text)
		case proto.KindThinking:
			if t := strings.TrimSpace(it.Text); t != "" {
				fmt.Fprintf(&b, "(agent, progress summary) %s\n", Clip(OneLine(t), 400))
			}
		case proto.KindToolUse:
			fmt.Fprintf(&b, "→ %s %s\n", it.ToolName, Clip(OneLine(ToolInputSummary(it.ToolName, it.ToolInput)), 200))
		case proto.KindToolResult:
			if it.IsError {
				fmt.Fprintf(&b, "  ✗ %s\n", Clip(OneLine(it.Text), 300))
			}
		case proto.KindNotice, proto.KindRecap:
			if it.Text != "" {
				fmt.Fprintf(&b, "(%s)\n", Clip(OneLine(it.Text), 300))
			}
		case proto.KindImage:
			b.WriteString("[image]\n")
		}
	}
	flushTools()
	return b.String()
}

// ToolInputSummary is the one-line gist of a tool call (command, file, url…).
func ToolInputSummary(name string, input json.RawMessage) string {
	var m map[string]any
	_ = json.Unmarshal(input, &m)
	for _, k := range []string{"command", "file_path", "url", "query", "pattern", "description", "prompt", "path"} {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}
