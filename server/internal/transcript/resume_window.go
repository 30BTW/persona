package transcript

import (
	"crypto/sha256"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ResumeWindow accepts a bounded suffix without the delivery ID only if
// the latest ordinary prompt is an unambiguous match for the admitted input.
// An earlier identical prompt must not win the normal first-match scan.
func ResumeWindow(items []proto.Item, id string, hash []byte, admitted time.Time) ([]proto.Item, bool) {
	if IsSystemTurnID(id) || len(hash) != sha256.Size || admitted.IsZero() {
		return nil, false
	}
	earliest := admitted.Add(-serverRestartKillSkew)
	match := -1
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.ToolUseID != "" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) ||
			it.From != "" || it.Injected != nil || prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
			continue
		}
		eligible := it.ClientMsgID == "" && it.Kind == proto.KindText && (it.TS.IsZero() || !it.TS.Before(earliest))
		if match < 0 {
			// Only the latest ordinary prompt can be the pending delivery.
			if !eligible || it.FullSize > 0 || !matchesTurnTextHash(it.Text, hash) {
				return nil, false
			}
			match = i
			continue
		}
		if !eligible {
			continue
		}
		if it.FullSize > 0 {
			// Failed and budget-skipped reads are both unresolved. A
			// compatible preview cannot prove that the match is unique.
			if possibleRepeat(it, items[match].Text) {
				return nil, false
			}
		} else if matchesTurnTextHash(it.Text, hash) {
			return nil, false
		}
	}
	if match < 0 {
		return nil, false
	}
	return items[match:], true
}

// possibleRepeat reports whether the uncut form of clip could still be full.
func possibleRepeat(clip proto.Item, full string) bool {
	seen := strings.TrimSpace(withoutFinalNote(strings.TrimSpace(DisplayUserPrompt(clip))))
	if strings.HasPrefix(strings.TrimSpace(full), seen) ||
		strings.HasPrefix(strings.TrimSpace(StripAutomaticPromptContext(full)), seen) {
		return true
	}
	if !contextCut(seen) {
		return false
	}
	// The cut may have removed the line that identifies an automatic block,
	// so only the words around the blocks can tell the inputs apart.
	words := compat.StripContextBlocks(seen, "", true)
	if open := nestedContextOpen.FindStringIndex(words); open != nil {
		words = words[:open[0]]
	}
	return strings.HasPrefix(strings.TrimSpace(compat.StripContextBlocks(full, "", true)), strings.TrimSpace(words))
}

// withoutFinalNote removes only the note that ends s. A user can paste
// text that already contains one, and what follows it is still visible.
func withoutFinalNote(s string) string {
	if i := strings.LastIndex(s, clipNoteStart); i >= 0 && !strings.Contains(s[i+1:], "\n") {
		return s[:i]
	}
	return s
}

// contextCut reports a context block whose body was shortened in place, or
// a leading automatic block that lost its closing tag.
func contextCut(s string) bool {
	for _, b := range compat.FindContextBlocks(s) {
		if strings.Contains(s[b.OpenEnd():b.CloseAt()], clipNoteStart) {
			return true
		}
	}
	_, end := compat.FindLeadingContextBlocks(s)
	open := automaticContextOpen.FindStringSubmatch(strings.TrimSpace(s[end:]))
	if open == nil {
		return false
	}
	attrs := strings.TrimSpace(open[1])
	return strings.HasPrefix(attrs, `kind="context" title="`) || strings.HasPrefix(attrs, `kind="compaction-recovery" title="`)
}
