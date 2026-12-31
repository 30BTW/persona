package claude

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/transcript"
)

var (
	pastePlaceholder = lazyre.New(`^\s*(?:\[Image #\d+\]\s*)*\[Pasted text #\d+`)
	boxChips         = lazyre.New(`\[(Image|Pasted text) #\d+[^\]]*\]`)
	attachedNote     = lazyre.New(`(?s)<attached_images>.*?</attached_images>`)
)

const attachedImagePath = "path:"

// VerifyPluginEnqueueLive accepts only a matching enqueue that survives in the
// same transcript file and has not started running.
func VerifyPluginEnqueueLive(obs peer.TranscriptObservation) bool {
	return liveQueueReceipt(obs)
}

// VerifyPeerEnqueueLive applies the same live-queue contract to peer inbox
// delivery; an inbox read or a busy process alone is not queue evidence.
func VerifyPeerEnqueueLive(obs peer.TranscriptObservation) bool {
	return liveQueueReceipt(obs)
}

// VerifyTerminalEnqueueLive also proves that a folded transcript placeholder
// belongs to this send. Exact text needs no box evidence; folded text does.
func VerifyTerminalEnqueueLive(obs peer.TranscriptObservation, text, ownedBox string) bool {
	if !liveQueueReceipt(obs) {
		return false
	}
	expected := transcript.StripAutomaticPromptContext(strings.TrimSpace(text))
	if expected != "" && obs.Enqueued == expected {
		return true
	}
	return FoldedPromptOwned(obs.Raw, text, ownedBox)
}

func liveQueueReceipt(obs peer.TranscriptObservation) bool {
	return obs.Candidate && obs.Seen && obs.Alive && obs.Consistent && obs.SameFile &&
		!obs.Started && !obs.Duplicate && obs.Enqueued != ""
}

// FoldedDraftOwner pins the placeholder identities observed for one send. Its
// zero value is unpinned; a different chip sequence permanently revokes it.
type FoldedDraftOwner = foldedDraftOwner

type foldedDraftOwner struct {
	box     string
	chips   []string
	invalid bool
}

// Note records a matching draft. Once pinned, only the same chip sequence may
// refresh the box; a changed sequence can never rebind ownership to a new draft.
func (o *foldedDraftOwner) Note(box, prompted string) {
	if o == nil || o.invalid {
		return
	}
	chips := boxChips.FindAllString(box, -1)
	if o.box != "" && !slices.Equal(chips, o.chips) {
		o.box, o.chips, o.invalid = "", nil, true
		return
	}
	if !PendingPrompt(box, prompted) {
		return
	}
	if o.box == "" {
		o.box, o.chips = box, chips
		return
	}
	o.box = box
}

// Box returns the owned draft, or empty after ownership was revoked.
func (o *foldedDraftOwner) Box() string {
	if o == nil || o.invalid {
		return ""
	}
	return o.box
}

// FoldedPromptOwned binds placeholder numbers to the draft observed for this
// send. A shape-only placeholder or an equal number of unrelated images is not
// ownership evidence.
func FoldedPromptOwned(raw, prompted, box string) bool {
	if raw == "" || box == "" || !ownedFoldedDraft(box, prompted) {
		return false
	}
	queuedChips, draftChips := boxChips.FindAllString(raw, -1), boxChips.FindAllString(box, -1)
	if len(queuedChips) == 0 || !slices.Equal(queuedChips, draftChips) {
		return false
	}
	remainder := attachedNote.ReplaceAllString(boxChips.ReplaceAllString(raw, ""), "")
	return strings.TrimSpace(remainder) == ""
}

// PendingPrompt matches the input just pasted, including text hidden behind a
// placeholder. Callers hold the input turn and stop once delivery is confirmed.
func PendingPrompt(box, prompted string) bool {
	return StillPrompted(box, prompted) || longPasteDraft(box, prompted) || ownPictures(box, prompted, false)
}

func ownedFoldedDraft(box, prompted string) bool {
	return longPasteDraft(box, prompted) || ownPictures(box, prompted, true)
}

func longPasteDraft(box, prompted string) bool {
	return LongPaste(prompted) && pastePlaceholder.MatchString(box) &&
		strings.TrimSpace(boxChips.ReplaceAllString(box, "")) == ""
}

// LongPaste reports whether Claude may collapse text into a paste placeholder.
func LongPaste(text string) bool {
	t := strings.TrimSpace(attachedNote.ReplaceAllString(text, ""))
	if t != "" && strings.Contains(attachedNote.FindString(text), "\n"+attachedImagePath) {
		return true
	}
	return strings.Count(t, "\n") >= 2 || len([]rune(t)) >= 800
}

// ownPictures preserves the delivery check's single unique-path proof when
// requireAll is false. A positive queue receipt sets it true and requires every
// complete upload path from this prompt in the observed box.
func ownPictures(box, prompted string, requireAll bool) bool {
	block := attachedNote.FindString(prompted)
	if block == "" || strings.TrimSpace(attachedNote.ReplaceAllString(prompted, "")) != "" {
		return false
	}
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	b := squash(boxChips.ReplaceAllString(box, ""))
	if !strings.HasPrefix(b, "<attached_images>") {
		return false
	}
	var want strings.Builder
	if requireAll {
		want.WriteString("<attached_images>")
	}
	paths := 0
	for _, line := range strings.Split(block, "\n") {
		path, ok := strings.CutPrefix(strings.TrimSpace(line), attachedImagePath)
		if !ok || strings.TrimSpace(path) == "" {
			continue
		}
		paths++
		if requireAll {
			want.WriteString(attachedImagePath)
			want.WriteString(squash(path))
			continue
		}
		if strings.Contains(b, attachedImagePath+squash(path)) {
			return true
		}
	}
	if requireAll {
		want.WriteString("</attached_images>")
		return paths > 0 && b == want.String()
	}
	return false
}

// StillPrompted compares the prompt's first visible words after removing chips
// and attached-image metadata.
func StillPrompted(box, prompted string) bool {
	squash := func(s string) []rune {
		return []rune(strings.Join(strings.Fields(boxChips.ReplaceAllString(s, "")), ""))
	}
	first := ""
	for _, line := range strings.Split(attachedNote.ReplaceAllString(prompted, ""), "\n") {
		if strings.TrimSpace(line) != "" {
			first = line
			break
		}
	}
	b, p := squash(box), squash(first)
	if len(p) > 12 {
		p = p[:12]
	}
	return len(p) > 0 && len(b) >= len(p) && string(b[:len(p)]) == string(p)
}

// QueuedMessageAbsorbed reports whether the queue-operation remove event at or after offset records text as
// absorbed mid-turn. It is the terminal Claude queue's own confirmation that a Send-now keypress was taken.
func QueuedMessageAbsorbed(path string, offset int64, text string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if _, err := f.Seek(offset, 0); err != nil {
		return false
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var event struct {
			Type      string `json:"type"`
			Operation string `json:"operation"`
			Reason    string `json:"reason"`
			Content   string `json:"content"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) == nil &&
			event.Type == "queue-operation" && event.Operation == "remove" &&
			event.Reason == "absorbed_mid_turn" && event.Content == text {
			return true
		}
	}
	return false
}
