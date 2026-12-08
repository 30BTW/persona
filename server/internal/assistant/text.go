package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Formatting for tool results and the hub's logs, the same the hub writes with (one copy, internal/textfmt).
var (
	clipMarkdown  = textfmt.ClipMarkdown
	clip          = textfmt.Clip
	oneLine       = textfmt.OneLine
	clipUTF8Bytes = textfmt.ClipBytes
	firstLine     = textfmt.FirstLine
	firstNonEmpty = textfmt.FirstNonEmpty
	planTitle     = textfmt.PlanTitle
	ago           = textfmt.Ago
	short         = textfmt.Short
	agentLabel    = textfmt.AgentLabel
	stateNames    = textfmt.StateNames
	// ixToolName and toolDisplayName name a card's tool for a sentence; the fleet's rows name it the same way
	// (fleetview.InteractionDetail).
	ixToolName      = textfmt.ToolName
	toolDisplayName = textfmt.ToolDisplayName
)

// cmpOr is s, or fallback when s is blank.
func cmpOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

const (
	defaultTranscriptBytes = 9000
	minTranscriptBytes     = 256
	maxTranscriptBytes     = 40000
)

type transcriptReadOptions struct {
	IncludeTools bool `json:"include_tools"`
	MaxBytes     int  `json:"max_bytes"`
}

// readTranscriptText keeps session metadata and the newest transcript bytes, including the tail of long replies.
// The byte budget includes the header and the omission notice.
func readTranscriptText(ctx context.Context, head, link string, items []proto.Item, opts transcriptReadOptions) string {
	limit := opts.MaxBytes
	if limit <= 0 {
		limit = defaultTranscriptBytes
	}
	limit = min(max(limit, minTranscriptBytes), maxTranscriptBytes)
	body := renderTranscript(link, items, opts.IncludeTools, 0)
	// A byte cut can drop the label that identifies a private line to the tool-result filter.
	if isOutwardReader(ctx) {
		head, body = outwardText(true, head), outwardText(true, body)
	}
	if len(head)+2+len(body) <= limit {
		return head + "\n\n" + body
	}

	// Reserve most of the budget for the conversation even when the session title is long.
	var omittedHead int
	if end := limit / 4; len(head) > end {
		for !utf8.RuneStart(head[end]) {
			end--
		}
		omittedHead = len(head) - end
		head = head[:end] + "…"
	}
	head += "\n\n"
	available := limit - len(head)
	start := transcriptTailStart(body, available)
	for {
		marker := fmt.Sprintf("… (omitted %d earlier bytes. Increase max_bytes or use turns=1.)\n", omittedHead+start)
		if len(marker)+len(body)-start <= available {
			return head + marker + body[start:]
		}
		start = transcriptTailStart(body, available-len(marker))
	}
}

// transcriptText keeps per-message clips and detailed tool lines for A2A and dispatch reads.
func transcriptText(head, link string, items []proto.Item) string {
	out := head + "\n\n" + renderTranscript(link, items, true, 4000)
	if len(out) > maxTranscriptBytes {
		out = "…(earlier part cut)\n" + out[transcriptTailStart(out, maxTranscriptBytes):]
	}
	return out
}

func transcriptTailStart(text string, limit int) int {
	start := max(0, len(text)-limit)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return start
}

// renderTranscript formats transcript items in order. A zero messageRunes leaves message text intact.
// Each message links to its item when link is the conversation's web page.
func renderTranscript(link string, items []proto.Item, includeTools bool, messageRunes int) string {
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
			who := "Agent"
			if it.Role == "user" {
				who = "User"
				if it.From != "" {
					who = "Message from " + it.From
				}
			}
			if l := itemLink(link, it.ID); l != "" {
				who += " (" + l + ")"
			}
			text := it.Text
			if it.Role == "assistant" {
				text = wire.AssistantCardText(text)
			}
			if messageRunes > 0 {
				text = clip(text, messageRunes)
			}
			fmt.Fprintf(&b, "%s: %s\n\n", who, text)
		case proto.KindThinking:
			if t := strings.TrimSpace(it.Text); t != "" {
				fmt.Fprintf(&b, "(agent, progress summary) %s\n", clip(oneLine(t), 400))
			}
		case proto.KindToolUse:
			fmt.Fprintf(&b, "→ %s %s\n", it.ToolName, clip(oneLine(toolSummary(it.ToolName, it.ToolInput)), 200))
		case proto.KindToolResult:
			if it.IsError {
				fmt.Fprintf(&b, "  ✗ %s\n", clip(oneLine(it.Text), 300))
			}
		case proto.KindNotice, proto.KindRecap:
			if it.Text != "" {
				fmt.Fprintf(&b, "(%s)\n", clip(oneLine(it.Text), 300))
			}
		case proto.KindImage:
			b.WriteString("[image]\n")
		}
	}
	flushTools()
	return b.String()
}

// toolSummary is the one-line gist of a tool call (command, file, url…).
func toolSummary(name string, input json.RawMessage) string {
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

// itemLink is the link to one item of a conversation whose page is link, "" when either is.
func itemLink(link, id string) string {
	if link == "" || id == "" {
		return ""
	}
	return deeplink.At(link, id)
}

func clipRunesTo(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
