package assistant

import (
	"context"
	"strings"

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
	// ixToolName names a card's tool for a sentence; the fleet's rows name it the same way
	// (fleetview.InteractionDetail).
	ixToolName = textfmt.ToolName
)

// cmpOr is s, or fallback when s is blank.
func cmpOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

const (
	defaultTranscriptBytes = textfmt.DefaultTranscriptBytes
	minTranscriptBytes     = textfmt.MinTranscriptBytes
	maxTranscriptBytes     = textfmt.MaxTranscriptBytes
)

type transcriptReadOptions struct {
	IncludeTools bool   `json:"include_tools"`
	MaxBytes     int    `json:"max_bytes"`
	Mode         string `json:"mode"`
	Offset       *int   `json:"offset"` // the byte a page starts at; absent, the read keeps the newest bytes
}

// readTranscriptText is textfmt.FormatTranscriptRead with links to the items and the outward reader's redaction.
func readTranscriptText(ctx context.Context, head, link string, items []proto.Item, opts transcriptReadOptions) string {
	var linkFn func(string) string
	if link != "" {
		linkFn = func(id string) string { return itemLink(link, id) }
	}
	var redact func(string) string
	if isOutwardReader(ctx) {
		redact = func(s string) string { return outwardText(true, s) }
	}
	return textfmt.FormatTranscriptRead(head, items, opts.IncludeTools, opts.MaxBytes, textfmt.TranscriptOffset(opts.Offset), opts.Mode, linkFn, redact)
}

// transcriptText keeps per-message clips and detailed tool lines for dispatch reads.
func transcriptText(head, link string, items []proto.Item) string {
	var linkFn func(string) string
	if link != "" {
		linkFn = func(id string) string { return itemLink(link, id) }
	}
	out := head + "\n\n" + textfmt.RenderTranscript(items, true, 4000, linkFn)
	if len(out) > maxTranscriptBytes {
		out = "…(earlier part cut)\n" + out[textfmt.TranscriptTailStart(out, maxTranscriptBytes):]
	}
	return out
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
