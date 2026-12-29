package peer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

// TranscriptAnchor identifies the transcript and byte offset captured before a
// send. Identity is the file's identity at that time, not a later path lookup.
type TranscriptAnchor = transcriptAnchor

type transcriptAnchor struct {
	Path     string
	Offset   int64
	Identity os.FileInfo
}

// NewTranscriptAnchor pins the current end and identity of path. An empty path
// or a stat failure leaves an anchor that can scan for delivery later but cannot
// support a positive live-queue receipt.
func NewTranscriptAnchor(path string) TranscriptAnchor {
	a := TranscriptAnchor{Path: path}
	if path != "" {
		if st, err := os.Stat(path); err == nil {
			a.Offset, a.Identity = st.Size(), st
		}
	}
	return a
}

// TranscriptObservation is one consistent read of a transcript. Candidate is
// the matching enqueue at EnqueueOffset; Alive tracks that exact line through
// later queue operations rather than finding equal text again.
type TranscriptObservation = transcriptObservation

type transcriptObservation struct {
	Anchor        TranscriptAnchor
	Candidate     bool
	Seen          bool
	Started       bool
	Alive         bool
	Duplicate     bool
	Consistent    bool
	SameFile      bool
	EnqueueOffset int64
	Enqueued      string
	Raw           string
}

// PluginTranscriptCursor reuses the queue baseline and complete-line offset
// across plugin confirmation polls. The first non-empty anchor pins the send.
type PluginTranscriptCursor = pluginTranscriptCursor

type pluginTranscriptCursor struct {
	core    transcriptCursor
	enabled bool
}

// NewPluginTranscriptCursor prepares incremental delivery and queue observation
// for one complete plugin message.
func NewPluginTranscriptCursor(text string) *PluginTranscriptCursor {
	needle := PluginNeedle(text)
	c := &pluginTranscriptCursor{enabled: needle != ""}
	c.core.candidate = func(_ int64, content string) bool {
		return strings.TrimSpace(content) == strings.TrimSpace(text)
	}
	c.core.delivered = func(line []byte) bool {
		return pluginLineSeen(line, needle)
	}
	return c
}

// Observe reads only complete records appended since the previous call. A file
// replacement or shrink resets the cursor and reconstructs from the beginning.
func (c *pluginTranscriptCursor) Observe(anchor TranscriptAnchor) TranscriptObservation {
	if c == nil {
		return TranscriptObservation{Anchor: anchor}
	}
	if c.core.anchor.Path == "" {
		c.core.anchor = anchor
	}
	if !c.enabled {
		return TranscriptObservation{Anchor: c.core.anchor}
	}
	if anchor.Path == "" {
		c.core.out.SameFile = false
		return c.core.out
	}
	if c.core.path == "" {
		c.core.path = anchor.Path
	} else if c.core.path != anchor.Path {
		c.core.path, c.core.pathChanged = anchor.Path, true
	}
	return c.core.observe()
}

// ObservePluginTranscriptFile reads delivery and live-queue evidence for one
// plugin message. Only the complete trimmed text identifies its enqueue; the
// shorter needle is used solely for the pre-existing delivery check.
func ObservePluginTranscriptFile(anchor TranscriptAnchor, text string) TranscriptObservation {
	return NewPluginTranscriptCursor(text).Observe(anchor)
}

// ObservePeerTranscriptFile reads delivery and live-queue evidence for one
// peer-inbox message. Its complete rendered envelope body must equal this send.
func ObservePeerTranscriptFile(anchor TranscriptAnchor, text string) TranscriptObservation {
	needle := Needle(text)
	if needle == "" {
		return TranscriptObservation{Anchor: anchor}
	}
	return ObserveTranscriptFile(anchor, func(_ int64, content string) bool {
		return peerContentExact(content, text)
	}, func(line []byte) bool {
		return lineSeen(line, needle)
	})
}

func peerContentExact(content, text string) bool {
	match := EnvelopeRe.FindStringSubmatch(strings.TrimSpace(content))
	if match == nil {
		return false
	}
	body := match[7]
	escaped := closeRe.ReplaceAllString(text, `<\$1`)
	if owner, ok := prompts.PeerMessageBody(body); ok {
		return owner == escaped
	}
	_, relay, ok := prompts.PeerRelayBody(body)
	return ok && relay == escaped
}

type transcriptCursor struct {
	anchor    TranscriptAnchor
	path      string
	candidate func(offset int64, content string) bool
	delivered func(line []byte) bool

	out            TranscriptObservation
	meta           transcript.Meta
	tracker        transcriptQueueTracker
	candidateID    int
	identity       os.FileInfo
	offset         int64
	deliveryOffset int64
	size           int64
	seq            int
	initialized    bool
	fileChanged    bool
	pathChanged    bool
}

// ObserveTranscriptFile opens path once, checks its identity against anchor,
// and reconstructs the queue while selecting at most one candidate enqueue.
func ObserveTranscriptFile(anchor TranscriptAnchor, candidate func(offset int64, content string) bool, delivered func(line []byte) bool) TranscriptObservation {
	c := transcriptCursor{anchor: anchor, path: anchor.Path, candidate: candidate, delivered: delivered}
	return c.observe()
}

// observe retains complete-line and queue state between calls. It reads only
// from offset within one stat snapshot, and resets after replacement or shrink.
func (c *transcriptCursor) observe() TranscriptObservation {
	c.out.Anchor = c.anchor
	if c.path == "" || c.anchor.Offset < 0 {
		c.out.SameFile, c.out.Consistent = false, false
		return c.out
	}
	f, err := os.Open(c.path)
	if err != nil {
		c.out.SameFile, c.out.Consistent = false, false
		return c.out
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		c.out.SameFile, c.out.Consistent = false, false
		return c.out
	}
	samePath := c.path == c.anchor.Path
	anchorChanged := samePath && c.anchor.Identity != nil && (!os.SameFile(c.anchor.Identity, st) || st.Size() < c.anchor.Offset)
	shrank := c.initialized && (st.Size() < c.size || st.Size() < c.offset)
	replaced := c.initialized && (c.identity == nil || !os.SameFile(c.identity, st))
	if anchorChanged || shrank || c.pathChanged {
		c.fileChanged = true
	}
	reset := !c.initialized || replaced || shrank || c.pathChanged
	if reset {
		threshold := int64(0)
		if samePath && !anchorChanged && !replaced && !shrank && !c.pathChanged {
			threshold = c.anchor.Offset
		}
		c.reset(threshold)
	}
	unchanged := !reset && st.Size() == c.size
	c.identity, c.initialized, c.size = st, true, st.Size()
	c.out.SameFile = samePath && !c.fileChanged && c.anchor.Identity != nil && os.SameFile(c.anchor.Identity, st) && st.Size() >= c.anchor.Offset
	if unchanged {
		c.out.Alive = c.out.Candidate && c.tracker.contains(c.candidateID)
		return c.out
	}
	if st.Size() > c.offset {
		if _, err := f.Seek(c.offset, io.SeekStart); err != nil {
			c.out.Consistent = false
			return c.out
		}
		c.readSnapshot(f, st.Size()-c.offset)
	}
	c.out.Alive = c.out.Candidate && c.tracker.contains(c.candidateID)
	return c.out
}

// readSnapshot never consumes bytes appended after size was statted. An
// unterminated record remains for the next snapshot, when its suffix arrives.
func (c *transcriptCursor) readSnapshot(r io.Reader, size int64) {
	br := bufio.NewReaderSize(io.LimitReader(r, size), 64<<10)
	for {
		line, readErr := br.ReadBytes('\n')
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				c.out.Consistent = false
			}
			return
		}
		line = bytes.TrimSuffix(line, []byte("\n"))
		c.observeLine(line)
		c.offset += int64(len(line)) + 1
		c.seq++
	}
}

func (c *transcriptCursor) reset(deliveryOffset int64) {
	c.out = TranscriptObservation{Anchor: c.anchor, Consistent: true}
	c.meta = transcript.Meta{}
	c.tracker = transcriptQueueTracker{}
	c.candidateID, c.offset, c.size, c.seq = 0, 0, 0, 0
	c.deliveryOffset, c.pathChanged = deliveryOffset, false
}

// observeLine applies one complete JSONL record at the cursor's current offset.
// Only genuine user input or a queued command starts a queued candidate; tool
// results, metadata, and sidechain records do not.
func (c *transcriptCursor) observeLine(line []byte) {
	var head struct {
		Type        string          `json:"type"`
		Operation   string          `json:"operation"`
		Content     json.RawMessage `json:"content"`
		IsMeta      bool            `json:"isMeta"`
		IsSidechain bool            `json:"isSidechain"`
		Attachment  struct {
			Type string `json:"type"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &head) != nil {
		return
	}
	offset := c.offset
	if offset >= c.deliveryOffset && c.delivered != nil && c.delivered(line) {
		c.out.Seen = true
	}
	if head.Type == "queue-operation" {
		var content string
		if len(head.Content) > 0 && json.Unmarshal(head.Content, &content) != nil {
			c.out.Consistent = false
		}
		matched := offset >= c.deliveryOffset && head.Operation == "enqueue" && c.candidate != nil && c.candidate(offset, content)
		id, projected := c.tracker.apply(head.Operation, content)
		transcript.ParseLine(c.seq+1, line, &c.meta)
		if !slices.Equal(c.tracker.visible(), c.meta.Queue) {
			c.out.Consistent = false
		}
		if matched && id != 0 {
			c.out.Seen = true
			if c.out.Candidate {
				c.out.Duplicate = true
			} else {
				c.out.Candidate, c.candidateID = true, id
				c.out.EnqueueOffset, c.out.Enqueued, c.out.Raw = offset, projected, content
				c.out.Duplicate = c.tracker.sameText(id, projected)
			}
		} else if c.out.Candidate && id != 0 && projected != "" && projected == c.out.Enqueued {
			c.out.Duplicate = true
		}
	}
	if c.out.Candidate && offset > c.out.EnqueueOffset && !head.IsMeta && !head.IsSidechain {
		if head.Type == "attachment" && head.Attachment.Type == "queued_command" ||
			head.Type == "user" && hasUserTurnInput(line) {
			c.out.Started = true
		}
	}
}

func hasUserTurnInput(line []byte) bool {
	var head struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &head) != nil {
		return false
	}
	var text string
	if json.Unmarshal(head.Message.Content, &text) == nil {
		return strings.TrimSpace(text) != ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(head.Message.Content, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		if block.Type == "image" || block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			return true
		}
	}
	return false
}

type transcriptQueueSlot struct {
	id   int
	text string
	key  string
}

type transcriptQueueTracker struct {
	slots []transcriptQueueSlot
	next  int
}

// apply mirrors the queue operations while retaining a distinct identity for
// every enqueue. visible is checked against transcript.Meta after the same line.
func (q *transcriptQueueTracker) apply(operation, content string) (int, string) {
	if strings.Contains(content, "<task-notification>") {
		return 0, ""
	}
	if operation == "enqueue" {
		if strings.TrimSpace(content) == "" {
			return 0, ""
		}
		projected := projectedQueueText(content)
		q.next++
		key := strings.TrimSpace(content)
		if projected != "" {
			key = projected
		}
		q.slots = append(q.slots, transcriptQueueSlot{id: q.next, text: projected, key: key})
		return q.next, projected
	}
	key := strings.TrimSpace(content)
	if projected := projectedQueueText(content); projected != "" {
		key = projected
	}
	removeOne := func() bool {
		for i, slot := range q.slots {
			if slot.key == key {
				q.slots = append(q.slots[:i:i], q.slots[i+1:]...)
				return true
			}
		}
		return false
	}
	switch operation {
	case "dequeue":
		if len(q.slots) > 0 {
			q.slots = q.slots[1:]
		}
	case "remove", "popOne", "popAll":
		if key == "" || !removeOne() {
			if operation == "popAll" {
				q.slots = nil
			} else if len(q.slots) > 0 {
				q.slots = q.slots[1:]
			}
		}
	}
	return 0, ""
}

func projectedQueueText(content string) string {
	line, _ := json.Marshal(struct {
		Type      string `json:"type"`
		Operation string `json:"operation"`
		Content   string `json:"content"`
	}{Type: "queue-operation", Operation: "enqueue", Content: content})
	var meta transcript.Meta
	transcript.ParseLine(0, line, &meta)
	if len(meta.Queue) == 1 {
		return meta.Queue[0]
	}
	return ""
}

func (q *transcriptQueueTracker) visible() []string {
	var out []string
	for _, slot := range q.slots {
		if slot.text != "" {
			out = append(out, slot.text)
		}
	}
	return out
}

func (q *transcriptQueueTracker) contains(id int) bool {
	return slices.ContainsFunc(q.slots, func(slot transcriptQueueSlot) bool { return slot.id == id })
}

func (q *transcriptQueueTracker) sameText(id int, text string) bool {
	return text != "" && slices.ContainsFunc(q.slots, func(slot transcriptQueueSlot) bool {
		return slot.id != id && slot.text == text
	})
}
