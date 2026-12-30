package transcript

import (
	"crypto/sha256"
	"fmt"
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
	// The note can be the only text after a handoff. Both the display
	// helper and TrimSpace can consume its leading newline.
	if _, total, ok := finalNote(clip.Text); ok && cutTextTotal(clip, total) {
		clip.Text = withoutFinalNote(clip.Text)
	}
	seen := strings.TrimSpace(DisplayUserPrompt(clip))
	raw := strings.TrimSpace(full)
	plain := strings.TrimSpace(StripAutomaticPromptContext(full))
	if strings.HasPrefix(raw, seen) || strings.HasPrefix(plain, seen) {
		return true
	}
	return matchesClippedContexts(seen, plain) || (raw != plain && matchesClippedContexts(seen, raw))
}

// lightContexts keeps the opening tag, a body prefix and the text after
// each block. Skip only the unseen part of a quoted body in full.
func matchesClippedContexts(seen, full string) bool {
	_, leadingEnd := compat.FindLeadingContextBlocks(seen)
	blocks := compat.FindContextBlocks(full)
	end := func(used int) int { // where the text after the used blocks starts
		if used == 0 {
			return 0
		}
		return blocks[used-1].End()
	}
	// The cut may hide the instruction that identifies an automatic block,
	// so a leading one can be absent from full or be a user quote in it. Keep
	// each distinct number of blocks of full matched so far, in order. That
	// bounds the work by the two block counts, however many share a tag.
	reached, prev := []int{0}, 0
	for _, b := range compat.FindContextBlocks(seen) {
		body := strings.TrimSuffix(seen[b.OpenEnd():b.CloseAt()], "\n")
		prefix := withoutFinalNote(body)
		absent := prefix != body && b.End() <= leadingEnd && couldBeAutomatic(b.Attrs())
		quoted := func(used int) bool {
			if used == len(blocks) {
				return false
			}
			f := blocks[used]
			actual := full[f.OpenEnd():f.CloseAt()]
			return seen[b.Start():b.OpenEnd()] == full[f.Start():f.OpenEnd()] &&
				strings.TrimSpace(seen[prev:b.Start()]) == strings.TrimSpace(full[end(used):f.Start()]) &&
				(seen[b.OpenEnd():b.CloseAt()] == actual || prefix != body && strings.HasPrefix(actual, prefix))
		}
		var next []int
		for _, used := range reached {
			if absent && (len(next) == 0 || next[len(next)-1] != used) {
				next = append(next, used)
			}
			if quoted(used) {
				next = append(next, used+1)
			}
		}
		if len(next) == 0 {
			return false
		}
		reached, prev = next, b.End()
	}
	tail := strings.TrimSpace(seen[prev:])
	if prev == leadingEnd {
		// Nothing after an unclosed block is visible, so if it may be
		// automatic no user text is left to compare.
		if open := automaticContextOpen.FindStringSubmatch(tail); open != nil && couldBeAutomatic(open[1]) {
			return true
		}
	}
	for _, used := range reached {
		if strings.HasPrefix(strings.TrimSpace(full[end(used):]), tail) {
			return true
		}
	}
	return false
}

func couldBeAutomatic(attrs string) bool {
	attrs = strings.TrimSpace(attrs)
	return strings.HasPrefix(attrs, `kind="context" title="`) || strings.HasPrefix(attrs, `kind="compaction-recovery" title="`)
}

// cutTextTotal reports whether a final note naming total bytes marks a cut
// in clip's own text. When only context blocks were shortened, the words
// after them are whole and the user may have pasted the note.
func cutTextTotal(clip proto.Item, total int) bool {
	// A page cut names FullSize. The parser's earlier cut at maxTextLen names
	// the larger source, and its note makes FullSize exceed that limit too.
	return total == clip.FullSize || (total > maxTextLen && clip.FullSize > maxTextLen)
}

// withoutFinalNote removes only the note that ends s. A user can paste
// text that already contains one, and what follows it is still visible.
func withoutFinalNote(s string) string {
	if i, _, ok := finalNote(s); ok {
		return s[:i]
	}
	return s
}

// finalNote finds the note that ends s and the byte count it names.
func finalNote(s string) (start, total int, ok bool) {
	i := strings.LastIndex(s, clipNotePrefix)
	if i < 0 {
		return 0, 0, false
	}
	if _, err := fmt.Sscanf(s[i:], clipNoteFormat, &total); err != nil || s[i:] != ClipNote(total) {
		return 0, 0, false
	}
	return i, total, true
}
