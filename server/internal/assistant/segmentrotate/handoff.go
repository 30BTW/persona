package segmentrotate

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Explicit UTF-8 byte ceilings for cross-segment handoff injection.
// Keeping each component and the total rendered <persona-context> block strictly bounded
// prevents snowball growth across repeated rotations while staying coordinated with live
// snapshots, Conversation Topics, and RecoveryOnly compaction recovery.
const (
	SummaryMaxBytes     = 12000
	RecentMaxTurns      = 12
	RecentTurnMaxBytes  = 1200
	RecentTotalMaxBytes = 6000
	BlockMaxBytes       = 16 * 1024
	MetaMaxBytes        = 256
)

// IsCompactionItem reports whether an item marks a compaction checkpoint in a transcript.
func IsCompactionItem(it proto.Item) bool {
	return it.Compact != nil || (it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice)
}

// ClipUTF8Bytes truncates s to at most maxBytes valid UTF-8 bytes, appending a trailing ellipsis
// when truncated so multi-byte characters are never split.
func ClipUTF8Bytes(s string, maxBytes int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return ""
	}
	n := maxBytes - 3
	for n > 0 && !utf8.ValidString(s[:n]) {
		n--
	}
	return strings.TrimSpace(s[:n]) + "…"
}

// escapedHTMLContextTag restores full HTML-escaped Persona context tags (&lt;persona-context ...&gt;)
// in addition to prompts.UnescapeContextBody (&lt;persona-context ...>).
var escapedHTMLContextTag = lazyre.New(`(?i)&lt;(\s*/?\s*` + compat.ContextPattern() + `\b[^<>\n]*?)&gt;`)

// SanitizeText normalizes invalid UTF-8 and strips injected Persona/system context blocks
// (including escaped <persona-context> blocks echoed from an earlier segment handoff) so
// repeated rotations never recursively nest or duplicate prior context/recovery wrappers.
func SanitizeText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	s = transcript.StripInjected(s)
	unescaped := escapedHTMLContextTag.ReplaceAllString(s, "<$1>")
	unescaped = prompts.UnescapeContextBody(unescaped)
	if unescaped != s {
		s = transcript.StripInjected(unescaped)
	}
	return strings.TrimSpace(s)
}

// BoundHandoff sanitizes and enforces UTF-8 byte limits on every cross-segment handoff field.
func BoundHandoff(fromLauncher, fromModel, summary string, recent []prompts.HandoffTurn, partial bool) (launcher, model, outSummary string, outRecent []prompts.HandoffTurn, outPartial bool) {
	outPartial = partial
	if fromLauncher != "" {
		launcher = ClipUTF8Bytes(SanitizeText(fromLauncher), MetaMaxBytes)
	}
	if fromModel != "" {
		model = ClipUTF8Bytes(SanitizeText(fromModel), MetaMaxBytes)
	}
	if summary != "" {
		clean := SanitizeText(summary)
		if len(clean) > SummaryMaxBytes {
			clean = ClipUTF8Bytes(clean, SummaryMaxBytes)
			outPartial = true
		}
		outSummary = clean
	}
	if len(recent) > 0 {
		cleaned := make([]prompts.HandoffTurn, 0, len(recent))
		for _, t := range recent {
			text := SanitizeText(t.Text)
			if text == "" {
				continue
			}
			if len(text) > RecentTurnMaxBytes {
				text = ClipUTF8Bytes(text, RecentTurnMaxBytes)
				outPartial = true
			}
			cleaned = append(cleaned, prompts.HandoffTurn{Role: t.Role, Text: text})
		}
		if len(cleaned) > RecentMaxTurns {
			cleaned = cleaned[len(cleaned)-RecentMaxTurns:]
			outPartial = true
		}
		total := 0
		cut := 0
		for i := len(cleaned) - 1; i >= 0; i-- {
			turnBytes := len(cleaned[i].Role) + 2 + len(cleaned[i].Text) + 1
			if total+turnBytes > RecentTotalMaxBytes {
				cut = i + 1
				outPartial = true
				break
			}
			total += turnBytes
		}
		if cut > 0 {
			cleaned = cleaned[cut:]
		}
		outRecent = cleaned
	}
	return launcher, model, outSummary, outRecent, outPartial
}

// RenderBoundedHandoff renders prompts.RenderSegmentHandoff while guaranteeing that the injected
// <persona-context> block never exceeds BlockMaxBytes valid UTF-8 bytes and never truncates text.
func RenderBoundedHandoff(language, fromLauncher, fromModel, summary string, recent []prompts.HandoffTurn, partial bool, text string) string {
	launcher, model, cleanSummary, cleanRecent, isPartial := BoundHandoff(fromLauncher, fromModel, summary, recent, partial)
	renderBlock := func(curSummary string, curRecent []prompts.HandoffTurn, curPartial bool, body string) string {
		return prompts.RenderSegmentHandoff(prompts.SegmentHandoff{
			Language:     language,
			FromLauncher: launcher,
			FromModel:    model,
			Summary:      curSummary,
			Recent:       curRecent,
			Text:         body,
			Partial:      curPartial,
		})
	}
	if len(renderBlock(cleanSummary, cleanRecent, isPartial, "")) > BlockMaxBytes {
		isPartial = true
		for len(cleanRecent) > 0 && len(renderBlock(cleanSummary, cleanRecent, isPartial, "")) > BlockMaxBytes {
			cleanRecent = cleanRecent[1:]
		}
		if len(renderBlock(cleanSummary, cleanRecent, isPartial, "")) > BlockMaxBytes && cleanSummary != "" {
			orig := cleanSummary
			firstTooLong := sort.Search(len(orig)+1, func(budget int) bool {
				return len(renderBlock(ClipUTF8Bytes(orig, budget), cleanRecent, isPartial, "")) > BlockMaxBytes
			})
			if firstTooLong > 0 {
				cleanSummary = ClipUTF8Bytes(orig, firstTooLong-1)
			} else {
				cleanSummary = ""
			}
		}
	}
	return renderBlock(cleanSummary, cleanRecent, isPartial, text)
}
