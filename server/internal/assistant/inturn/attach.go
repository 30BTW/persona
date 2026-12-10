package inturn

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// MaxInlineToolResultBytes is the most model-visible payload a tool result may carry, including its appended
// in-turn block. Runtimes commonly externalize or head-truncate MCP results around 10 KiB: compact tool discovery
// stays at 8 KiB and transcript/knowledge reads default to 9000 bytes. The extra room below 10 KiB covers JSON
// framing and several content blocks. Staying under this ceiling is what keeps an appended notice in the preview
// the model actually reads.
const MaxInlineToolResultBytes = 8 << 10

// ResultBytes is the model-visible payload size of res: every text block's text plus non-text data (image data is
// base64 on the wire). ToolViews are not model content and are deliberately not counted. JSON field framing is
// left to the margin in MaxInlineToolResultBytes.
func ResultBytes(res proto.ToolResult) int {
	n := 0
	for _, c := range res.Content {
		n += len(c.Text) + len(c.Data)
	}
	return n
}

// InlineBudget says how many bytes may still be appended to res without crossing MaxInlineToolResultBytes.
// An error result is not a delivery vehicle: runtimes give the failure their own rendering, so held notifications
// wait for a successful call or the turn-end delivery path. When ok is false the caller must not take or claim
// anything: the held entries stay in the book and their durable queues.
func InlineBudget(res proto.ToolResult) (budget int, ok bool) {
	if res.IsError {
		return 0, false
	}
	budget = MaxInlineToolResultBytes - ResultBytes(res)
	if budget <= 0 {
		return 0, false
	}
	return budget, true
}

// TakeFitting is TakeMatching with a ceiling on the merged text of the taken entries. Matching entries are considered
// oldest first. Once the next entry would make Merge(texts) exceed maxBytes, that entry and every later matching
// entry stay in the book for a later, smaller result; entries rejected by accept stay too. Counting the rendered
// Merge, not just the individual texts, includes its numbering header. Expired entries are dropped as in TakeMatching.
func (b *Book[T]) TakeFitting(to string, now time.Time, accept func(T) bool, textOf func(T) string, maxBytes int) []T {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	list := b.notes[to]
	var taken []T
	var rest []note[T]
	var texts []string
	blocked := false
	for _, n := range list {
		if now.Sub(n.at) > maxAge {
			continue
		}
		if accept != nil && !accept(n.v) {
			rest = append(rest, n)
			continue
		}
		if blocked {
			rest = append(rest, n)
			continue
		}
		candidate := append(slices.Clone(texts), textOf(n.v))
		if len(Merge(candidate)) > maxBytes {
			blocked = true
			rest = append(rest, n)
			continue
		}
		texts = candidate
		taken = append(taken, n.v)
	}
	if len(rest) == 0 {
		delete(b.notes, to)
	} else {
		b.notes[to] = rest
	}
	return taken
}
