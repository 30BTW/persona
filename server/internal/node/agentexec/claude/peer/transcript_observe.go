package peer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// coldObserveWindow bounds how far before anchor.Offset a cold observation
	// without a valid checkpoint reads to recover pre-existing queue entries.
	// Matches transcripttail.Window (384 KiB) so long multi-MB histories stay O(1).
	coldObserveWindow int64 = 384 << 10

	// maxPoppedPending bounds recently popped non-started queue entries retained
	// to attribute a following queued_command or user absorption record.
	maxPoppedPending = 64
)

var (
	observeReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 64<<10) }}

	queueOpMarker    = []byte(`"queue-operation"`)
	queuedCmdMarker  = []byte(`"queued_command"`)
	userMarker       = []byte(`"user"`)
	toolResultMarker = []byte(`"tool_result"`)
)

// TranscriptQueueCheckpoint is an immutable queue baseline captured at a
// complete-line offset of one transcript file. Passing it through
// TranscriptAnchor.Checkpoint lets later observations resume in O(delta) when
// the file identity still holds.
type TranscriptQueueCheckpoint = transcriptQueueCheckpoint

type transcriptQueueCheckpoint struct {
	path     string
	identity os.FileInfo
	offset   int64
	seq      int
	slots    []transcriptQueueSlot
	popped   []transcriptQueueSlot
	next     int
}

// Offset reports the complete-line byte offset covered by this checkpoint.
func (cp *transcriptQueueCheckpoint) Offset() int64 {
	if cp == nil {
		return 0
	}
	return cp.offset
}

// TranscriptAnchor identifies the transcript and byte offset captured before a
// send. Identity is the file's identity at that time, not a later path lookup.
type TranscriptAnchor = transcriptAnchor

type transcriptAnchor struct {
	Path       string
	Offset     int64
	Identity   os.FileInfo
	Checkpoint *TranscriptQueueCheckpoint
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
	checkpoint    *transcriptQueueCheckpoint
}

// Checkpoint returns a reusable queue checkpoint when this observation stayed
// consistent on the anchored file, or nil otherwise.
func (o transcriptObservation) Checkpoint() *TranscriptQueueCheckpoint {
	return o.checkpoint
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
// replacement or shrink resets the cursor and reconstructs within bounded history.
func (c *pluginTranscriptCursor) Observe(anchor TranscriptAnchor) TranscriptObservation {
	return c.ObserveContext(context.Background(), anchor)
}

// ObserveContext is Observe honoring ctx cancellation during transcript reads.
func (c *pluginTranscriptCursor) ObserveContext(ctx context.Context, anchor TranscriptAnchor) TranscriptObservation {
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
		c.core.out.checkpoint = nil
		return c.core.out
	}
	if c.core.path == "" {
		c.core.path = anchor.Path
	} else if c.core.path != anchor.Path {
		c.core.path, c.core.pathChanged = anchor.Path, true
	}
	return c.core.observe(ctx)
}

// Checkpoint returns the cursor's latest consistent same-file queue checkpoint.
func (c *pluginTranscriptCursor) Checkpoint() *TranscriptQueueCheckpoint {
	if c == nil {
		return nil
	}
	return c.core.checkpoint()
}

// ObservePluginTranscriptFile reads delivery and live-queue evidence for one
// plugin message. Only the complete trimmed text identifies its enqueue; the
// shorter needle is used solely for the pre-existing delivery check.
func ObservePluginTranscriptFile(anchor TranscriptAnchor, text string) TranscriptObservation {
	return ObservePluginTranscriptFileContext(context.Background(), anchor, text)
}

// ObservePluginTranscriptFileContext is ObservePluginTranscriptFile honoring ctx cancellation.
func ObservePluginTranscriptFileContext(ctx context.Context, anchor TranscriptAnchor, text string) TranscriptObservation {
	return NewPluginTranscriptCursor(text).ObserveContext(ctx, anchor)
}

// ObservePeerTranscriptFile reads delivery and live-queue evidence for one
// peer-inbox message. Its complete rendered envelope body must equal this send.
func ObservePeerTranscriptFile(anchor TranscriptAnchor, text string) TranscriptObservation {
	return ObservePeerTranscriptFileContext(context.Background(), anchor, text)
}

// ObservePeerTranscriptFileContext is ObservePeerTranscriptFile honoring ctx cancellation.
func ObservePeerTranscriptFileContext(ctx context.Context, anchor TranscriptAnchor, text string) TranscriptObservation {
	needle := Needle(text)
	if needle == "" {
		return TranscriptObservation{Anchor: anchor}
	}
	return ObserveTranscriptFileContext(ctx, anchor, func(_ int64, content string) bool {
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
	bytesRead      int64
	seq            int
	initialized    bool
	baselineLoaded bool
	skipPartial    bool
	fileChanged    bool
	pathChanged    bool
}

// ObserveTranscriptFile opens path once, checks its identity against anchor,
// and reconstructs the queue within a bounded checkpoint/window while selecting
// at most one candidate enqueue.
func ObserveTranscriptFile(anchor TranscriptAnchor, candidate func(offset int64, content string) bool, delivered func(line []byte) bool) TranscriptObservation {
	return ObserveTranscriptFileContext(context.Background(), anchor, candidate, delivered)
}

// ObserveTranscriptFileContext is ObserveTranscriptFile honoring ctx cancellation.
func ObserveTranscriptFileContext(ctx context.Context, anchor TranscriptAnchor, candidate func(offset int64, content string) bool, delivered func(line []byte) bool) TranscriptObservation {
	c := transcriptCursor{anchor: anchor, path: anchor.Path, candidate: candidate, delivered: delivered}
	return c.observe(ctx)
}

// observe retains complete-line and queue state between calls. It starts from a
// valid checkpoint or bounded pre-anchor window rather than offset 0, reads only
// within one stat snapshot, and resets fail-closed after replacement or shrink.
func (c *transcriptCursor) observe(ctx context.Context) TranscriptObservation {
	c.out.Anchor = c.anchor
	if ctx != nil && ctx.Err() != nil {
		out := c.out
		out.Consistent, out.checkpoint = false, nil
		return out
	}
	if c.path == "" || c.anchor.Offset < 0 {
		c.out.SameFile, c.out.Consistent, c.out.checkpoint = false, false, nil
		return c.out
	}
	f, err := os.Open(c.path)
	if err != nil {
		c.out.SameFile, c.out.Consistent, c.out.checkpoint = false, false, nil
		return c.out
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		c.out.SameFile, c.out.Consistent, c.out.checkpoint = false, false, nil
		return c.out
	}
	samePath := c.path == c.anchor.Path
	anchorChanged := samePath && c.anchor.Identity != nil && (!os.SameFile(c.anchor.Identity, st) || st.Size() < c.anchor.Offset)
	shrank := c.initialized && (st.Size() < c.size || st.Size() < c.offset)
	replaced := c.initialized && (c.identity == nil || !os.SameFile(c.identity, st))
	if anchorChanged || replaced || shrank || c.pathChanged {
		c.fileChanged = true
	}
	reset := !c.initialized || replaced || shrank || c.pathChanged
	sameFile := samePath && !c.fileChanged && c.anchor.Identity != nil && os.SameFile(c.anchor.Identity, st) && st.Size() >= c.anchor.Offset
	if reset {
		threshold := int64(0)
		if samePath && !anchorChanged && !replaced && !shrank && !c.pathChanged {
			threshold = c.anchor.Offset
		}
		c.reset(threshold)
		if sameFile && st.Size() == c.anchor.Offset {
			// Nothing appended after anchor yet; defer bounded pre-anchor scan until bytes arrive.
			c.identity, c.initialized, c.size, c.offset = st, true, st.Size(), st.Size()
			c.baselineLoaded = false
			if !c.canReuseCheckpoint(st) && c.anchor.Offset > coldObserveWindow {
				c.out.Consistent = false
			}
			c.out.SameFile, c.out.Alive, c.out.checkpoint = true, false, nil
			return c.out
		}
		if sameFile {
			c.initFromCheckpointOrWindow(st)
		} else {
			c.initBoundedStart(st.Size())
		}
	} else if !c.baselineLoaded && st.Size() > c.size {
		c.initFromCheckpointOrWindow(st)
	}
	unchanged := !reset && st.Size() == c.size && (c.baselineLoaded || st.Size() == c.anchor.Offset)
	c.identity, c.initialized = st, true
	c.out.SameFile = sameFile
	if unchanged {
		c.out.Alive = c.out.Candidate && c.tracker.contains(c.candidateID)
		c.out.checkpoint = c.checkpoint()
		return c.out
	}
	if c.skipPartial {
		if _, err := f.Seek(c.offset-1, io.SeekStart); err != nil {
			c.out.Consistent, c.out.checkpoint = false, nil
			return c.out
		}
		if err := c.readFromPartialBoundary(ctx, f, st.Size()-(c.offset-1)); err != nil {
			if ctx != nil && ctx.Err() != nil {
				out := c.out
				out.Consistent, out.checkpoint = false, nil
				if !c.skipPartial {
					c.size = c.offset
				}
				return out
			}
			c.out.Consistent, c.out.checkpoint = false, nil
			return c.out
		}
		c.size = st.Size()
		c.out.Alive = c.out.Candidate && c.tracker.contains(c.candidateID)
		c.out.checkpoint = c.checkpoint()
		return c.out
	}
	if st.Size() > c.offset {
		if _, err := f.Seek(c.offset, io.SeekStart); err != nil {
			c.out.Consistent, c.out.checkpoint = false, nil
			return c.out
		}
		if err := c.readSnapshot(ctx, f, st.Size()-c.offset); err != nil {
			if ctx != nil && ctx.Err() != nil {
				c.size = c.offset
				out := c.out
				out.Consistent, out.checkpoint = false, nil
				return out
			}
			c.out.Consistent, c.out.checkpoint = false, nil
			c.size = c.offset
			return c.out
		}
	}
	c.size = st.Size()
	c.out.Alive = c.out.Candidate && c.tracker.contains(c.candidateID)
	c.out.checkpoint = c.checkpoint()
	return c.out
}

func (c *transcriptCursor) canReuseCheckpoint(st os.FileInfo) bool {
	cp := c.anchor.Checkpoint
	return cp != nil &&
		cp.path == c.path &&
		cp.identity != nil &&
		os.SameFile(cp.identity, st) &&
		cp.offset >= 0 &&
		cp.offset <= c.anchor.Offset &&
		cp.offset <= st.Size() &&
		c.anchor.Offset-cp.offset <= coldObserveWindow
}

func (c *transcriptCursor) initFromCheckpointOrWindow(st os.FileInfo) {
	if c.canReuseCheckpoint(st) {
		cp := c.anchor.Checkpoint
		c.tracker = transcriptQueueTracker{
			slots:  slices.Clone(cp.slots),
			popped: slices.Clone(cp.popped),
			next:   cp.next,
		}
		c.meta = rebuildMetaQueue(cp.slots)
		c.offset, c.seq = cp.offset, cp.seq
		c.skipPartial, c.baselineLoaded = false, true
		return
	}
	c.initBoundedStart(c.anchor.Offset)
}

func (c *transcriptCursor) initBoundedStart(limit int64) {
	start := max(int64(0), limit-coldObserveWindow)
	c.offset, c.seq = start, 0
	c.skipPartial = start > 0
	c.baselineLoaded = true
	if start > 0 {
		// Without a valid checkpoint covering [0, start), an older queue entry
		// enqueued before the cold window may still be live. Keep reads bounded
		// for delivery detection, but fail closed on queue consistency and never
		// emit a checkpoint from an incomplete baseline.
		c.out.Consistent = false
	}
}

func (c *transcriptCursor) checkpoint() *transcriptQueueCheckpoint {
	if !c.initialized || !c.baselineLoaded || !c.out.SameFile || !c.out.Consistent || c.identity == nil || c.skipPartial {
		return nil
	}
	return &transcriptQueueCheckpoint{
		path:     c.path,
		identity: c.identity,
		offset:   c.offset,
		seq:      c.seq,
		slots:    slices.Clone(c.tracker.slots),
		popped:   slices.Clone(c.tracker.popped),
		next:     c.tracker.next,
	}
}

func rebuildMetaQueue(slots []transcriptQueueSlot) transcript.Meta {
	var meta transcript.Meta
	for i, slot := range slots {
		line, _ := json.Marshal(struct {
			Type      string `json:"type"`
			Operation string `json:"operation"`
			Content   string `json:"content"`
		}{Type: "queue-operation", Operation: "enqueue", Content: slot.raw})
		transcript.ParseLine(i+1, line, &meta)
	}
	return meta
}

// readFromPartialBoundary skips the partial record starting at c.offset-1
// through its terminating '\n' and continues reading complete records from the
// same pooled buffered reader without a second seek.
func (c *transcriptCursor) readFromPartialBoundary(ctx context.Context, r io.Reader, limit int64) error {
	br := observeReaders.Get().(*bufio.Reader)
	br.Reset(io.LimitReader(r, limit))
	defer func() {
		br.Reset(nil)
		observeReaders.Put(br)
	}()
	var skipped int64
	for {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		chunk, err := br.ReadSlice('\n')
		skipped += int64(len(chunk))
		c.bytesRead += int64(len(chunk))
		if err == nil {
			c.offset = (c.offset - 1) + skipped
			c.skipPartial = false
			return c.readBufferedLines(ctx, br)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
}

// readSnapshot never consumes bytes appended after size was statted. An
// unterminated record remains for the next snapshot, when its suffix arrives.
func (c *transcriptCursor) readSnapshot(ctx context.Context, r io.Reader, size int64) error {
	br := observeReaders.Get().(*bufio.Reader)
	br.Reset(io.LimitReader(r, size))
	defer func() {
		br.Reset(nil)
		observeReaders.Put(br)
	}()
	return c.readBufferedLines(ctx, br)
}

func (c *transcriptCursor) readBufferedLines(ctx context.Context, br *bufio.Reader) error {
	for {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		preAnchor := c.offset < c.deliveryOffset
		chunk, readErr := br.ReadSlice('\n')
		if readErr == nil {
			lineLen := int64(len(chunk))
			c.bytesRead += lineLen
			c.observeLine(bytes.TrimSuffix(chunk, []byte("\n")))
			c.offset += lineLen
			c.seq++
			continue
		}
		if errors.Is(readErr, io.EOF) {
			c.bytesRead += int64(len(chunk))
			return nil
		}
		if !errors.Is(readErr, bufio.ErrBufferFull) {
			c.out.Consistent = false
			return readErr
		}
		line, total, complete, overflow, err := readOversizedLine(ctx, br, chunk, preAnchor)
		c.bytesRead += total
		if err != nil {
			return err
		}
		if !complete {
			return nil
		}
		if overflow {
			c.out.Consistent = false
		} else if len(line) > 0 {
			c.observeLine(line)
		}
		c.offset += total
		c.seq++
	}
}

// readOversizedLine handles lines longer than the 64 KiB reader buffer.
// Before deliveryOffset it streams without multi-MB allocations and fails closed
// only if an oversized line carried a queue-operation marker. At or after
// deliveryOffset it buffers up to scanMax bytes for full delivery/start parsing.
func readOversizedLine(ctx context.Context, br *bufio.Reader, first []byte, preAnchor bool) (line []byte, total int64, complete bool, overflow bool, err error) {
	total = int64(len(first))
	var overlap [32]byte
	overlapLen := 0
	var sawQueueOp, sawQueuedCmd, sawUser, sawToolResult bool

	scanChunk := func(chunk []byte) {
		if overlapLen > 0 {
			var bridge [64]byte
			n := copy(bridge[:], overlap[:overlapLen])
			m := min(len(chunk), 32)
			copy(bridge[n:], chunk[:m])
			win := bridge[:n+m]
			sawQueueOp = sawQueueOp || bytes.Contains(win, queueOpMarker)
			sawQueuedCmd = sawQueuedCmd || bytes.Contains(win, queuedCmdMarker)
			sawUser = sawUser || bytes.Contains(win, userMarker)
			sawToolResult = sawToolResult || bytes.Contains(win, toolResultMarker)
		}
		sawQueueOp = sawQueueOp || bytes.Contains(chunk, queueOpMarker)
		sawQueuedCmd = sawQueuedCmd || bytes.Contains(chunk, queuedCmdMarker)
		sawUser = sawUser || bytes.Contains(chunk, userMarker)
		sawToolResult = sawToolResult || bytes.Contains(chunk, toolResultMarker)
		if len(chunk) >= len(overlap) {
			overlapLen = copy(overlap[:], chunk[len(chunk)-len(overlap):])
		} else {
			keep := min(overlapLen, len(overlap)-len(chunk))
			copy(overlap[:], overlap[overlapLen-keep:overlapLen])
			overlapLen = keep + copy(overlap[keep:], chunk)
		}
	}

	scanChunk(first)
	var buf []byte
	buffering := !preAnchor
	if buffering {
		buf = append(make([]byte, 0, min(len(first)*2, scanMax)), first...)
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, total, false, false, ctx.Err()
		}
		chunk, readErr := br.ReadSlice('\n')
		total += int64(len(chunk))
		scanChunk(chunk)
		if buffering {
			if len(buf)+len(chunk) <= scanMax {
				buf = append(buf, chunk...)
			} else {
				buffering, buf = false, nil
			}
		}
		if readErr == nil {
			if preAnchor {
				return nil, total, true, sawQueueOp, nil
			}
			if buffering {
				return bytes.TrimSuffix(buf, []byte("\n")), total, true, false, nil
			}
			return nil, total, true, sawQueueOp || sawQueuedCmd || (sawUser && !sawToolResult), nil
		}
		if errors.Is(readErr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return nil, total, false, false, nil
		}
		return nil, total, false, false, readErr
	}
}

func (c *transcriptCursor) reset(deliveryOffset int64) {
	c.out = TranscriptObservation{Anchor: c.anchor, Consistent: true}
	c.meta = transcript.Meta{}
	c.tracker = transcriptQueueTracker{}
	c.candidateID, c.offset, c.size, c.seq = 0, 0, 0, 0
	c.deliveryOffset, c.pathChanged = deliveryOffset, false
	c.baselineLoaded, c.skipPartial = false, false
}

// observeLine applies one complete JSONL record at the cursor's current offset.
// Absorption and turn-start records are attributed to the specific queue entry
// instead of globally marking the candidate started.
func (c *transcriptCursor) observeLine(line []byte) {
	offset := c.offset
	postAnchor := offset >= c.deliveryOffset
	if postAnchor && c.delivered != nil && c.delivered(line) {
		c.out.Seen = true
	}
	hasQueueOp := bytes.Contains(line, queueOpMarker)
	checkStart := (postAnchor && c.out.Candidate) || c.tracker.hasUnstarted()
	hasStartHint := checkStart && (bytes.Contains(line, queuedCmdMarker) || bytes.Contains(line, userMarker))
	if !hasQueueOp && !hasStartHint {
		return
	}
	var head struct {
		Type        string          `json:"type"`
		UUID        string          `json:"uuid"`
		Operation   string          `json:"operation"`
		Content     json.RawMessage `json:"content"`
		IsMeta      bool            `json:"isMeta"`
		IsSidechain bool            `json:"isSidechain"`
		Origin      *recordOrigin   `json:"origin"`
		Message     struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type        string          `json:"type"`
			CommandMode string          `json:"commandMode"`
			SourceUUID  string          `json:"source_uuid"`
			Prompt      json.RawMessage `json:"prompt"`
			Origin      *recordOrigin   `json:"origin"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &head) != nil {
		return
	}
	if head.Type == "queue-operation" {
		var content string
		if len(head.Content) > 0 && json.Unmarshal(head.Content, &content) != nil {
			c.out.Consistent = false
		}
		matched := postAnchor && head.Operation == "enqueue" && c.candidate != nil && c.candidate(offset, content)
		id, projected := c.tracker.apply(head.Operation, content, head.UUID)
		transcript.ParseLine(c.seq+1, bytes.Clone(line), &c.meta)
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
		return
	}
	if head.IsMeta || head.IsSidechain {
		return
	}
	rec, ok := parseStartRecord(
		head.Type, head.Origin, head.Message.Content,
		head.Attachment.Type, head.Attachment.CommandMode, head.Attachment.SourceUUID, head.Attachment.Prompt, head.Attachment.Origin,
	)
	if !ok {
		return
	}
	afterCandidate := c.out.Candidate && offset > c.out.EnqueueOffset
	if c.tracker.attributeStart(rec, c.candidateID, afterCandidate) {
		c.out.Started = true
	}
}

type recordOrigin struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Body     string `json:"body"`
	From     string `json:"from"`
	Handback bool   `json:"handback"`
}

type startRecord struct {
	sourceUUID string
	key        string
	hasImages  bool
}

func parseStartRecord(
	recType string,
	msgOrigin *recordOrigin,
	msgContent json.RawMessage,
	attachType, attachMode, attachSourceUUID string,
	attachPrompt json.RawMessage,
	attachOrigin *recordOrigin,
) (startRecord, bool) {
	switch {
	case recType == "attachment" && attachType == "queued_command":
		if attachMode != "" && attachMode != "prompt" {
			return startRecord{}, false
		}
		if attachOrigin != nil && attachOrigin.Kind == "peer" && attachOrigin.Handback && attachOrigin.From != "" {
			return startRecord{}, false
		}
		text, hasImages, _ := extractBlocksContent(attachPrompt)
		if strings.Contains(text, "<task-notification>") {
			return startRecord{}, false
		}
		key := startRecordKey(text, attachOrigin)
		return startRecord{sourceUUID: attachSourceUUID, key: key, hasImages: hasImages}, true
	case recType == "user":
		text, hasImages, hasTurn := extractBlocksContent(msgContent)
		if !hasTurn || strings.Contains(text, "<task-notification>") {
			return startRecord{}, false
		}
		key := startRecordKey(text, msgOrigin)
		return startRecord{key: key, hasImages: hasImages}, true
	default:
		return startRecord{}, false
	}
}

func extractBlocksContent(raw json.RawMessage) (text string, hasImages bool, hasTurnInput bool) {
	if len(raw) == 0 {
		return "", false, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, false, strings.TrimSpace(s) != ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", false, false
	}
	var parts []string
	for _, block := range blocks {
		switch block.Type {
		case "image":
			hasImages, hasTurnInput = true, true
		case "text":
			if strings.TrimSpace(block.Text) != "" {
				parts = append(parts, block.Text)
				hasTurnInput = true
			}
		}
	}
	return strings.Join(parts, "\n"), hasImages, hasTurnInput
}

func startRecordKey(text string, origin *recordOrigin) string {
	raw := text
	if origin != nil && origin.Kind == "peer" && !strings.Contains(raw, "<cross-session-message") {
		body := strings.TrimSpace(origin.Body)
		if body == "" {
			body = strings.TrimSpace(text)
		}
		if body != "" {
			if origin.Name != "" {
				raw = "<cross-session-message from-name=\"" + origin.Name + "\">\n" + body + "\n</cross-session-message>"
			} else {
				raw = "<cross-session-message>\n" + body + "\n</cross-session-message>"
			}
		}
	}
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	if projected := projectedQueueText(raw); projected != "" {
		return projected
	}
	return strings.TrimSpace(raw)
}

type transcriptQueueSlot struct {
	id      int
	uuid    string
	raw     string
	text    string
	key     string
	started bool
}

type transcriptQueueTracker struct {
	slots  []transcriptQueueSlot
	popped []transcriptQueueSlot
	next   int
}

func (q *transcriptQueueTracker) recordPopped(slot transcriptQueueSlot) {
	if slot.started {
		return
	}
	q.popped = append(q.popped, slot)
	if len(q.popped) > maxPoppedPending {
		q.popped = q.popped[len(q.popped)-maxPoppedPending:]
	}
}

// apply mirrors the queue operations while retaining a distinct identity for
// every enqueue. visible is checked against transcript.Meta after the same line.
func (q *transcriptQueueTracker) apply(operation, content, uuid string) (int, string) {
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
		q.slots = append(q.slots, transcriptQueueSlot{
			id:   q.next,
			uuid: uuid,
			raw:  content,
			text: projected,
			key:  key,
		})
		return q.next, projected
	}
	key := strings.TrimSpace(content)
	if projected := projectedQueueText(content); projected != "" {
		key = projected
	}
	removeOne := func() bool {
		for i, slot := range q.slots {
			if slot.key == key {
				q.recordPopped(slot)
				q.slots = append(q.slots[:i:i], q.slots[i+1:]...)
				return true
			}
		}
		return false
	}
	switch operation {
	case "dequeue":
		if len(q.slots) > 0 {
			q.recordPopped(q.slots[0])
			q.slots = q.slots[1:]
		}
	case "remove", "popOne", "popAll":
		if key == "" || !removeOne() {
			if operation == "popAll" {
				for _, slot := range q.slots {
					q.recordPopped(slot)
				}
				q.slots = nil
			} else if len(q.slots) > 0 {
				q.recordPopped(q.slots[0])
				q.slots = q.slots[1:]
			}
		}
	}
	return 0, ""
}

func (q *transcriptQueueTracker) hasUnstarted() bool {
	if len(q.popped) > 0 {
		return true
	}
	return slices.ContainsFunc(q.slots, func(slot transcriptQueueSlot) bool { return !slot.started })
}

func (q *transcriptQueueTracker) markStartedByUUID(uuid string) (int, bool) {
	for i, slot := range q.popped {
		if slot.uuid == uuid {
			q.popped = append(q.popped[:i:i], q.popped[i+1:]...)
			return slot.id, true
		}
	}
	for i := range q.slots {
		if !q.slots[i].started && q.slots[i].uuid == uuid {
			q.slots[i].started = true
			return q.slots[i].id, true
		}
	}
	return 0, false
}

func (q *transcriptQueueTracker) markStartedByKey(key string) (int, bool) {
	for i, slot := range q.popped {
		if slot.key == key {
			q.popped = append(q.popped[:i:i], q.popped[i+1:]...)
			return slot.id, true
		}
	}
	for i := range q.slots {
		if !q.slots[i].started && q.slots[i].key == key {
			q.slots[i].started = true
			return q.slots[i].id, true
		}
	}
	return 0, false
}

func (q *transcriptQueueTracker) markStartedByID(id int) {
	for i, slot := range q.popped {
		if slot.id == id {
			q.popped = append(q.popped[:i:i], q.popped[i+1:]...)
			return
		}
	}
	for i := range q.slots {
		if q.slots[i].id == id {
			q.slots[i].started = true
			return
		}
	}
}

func (q *transcriptQueueTracker) attributeStart(rec startRecord, candidateID int, afterCandidate bool) bool {
	if rec.sourceUUID != "" {
		if id, ok := q.markStartedByUUID(rec.sourceUUID); ok {
			return afterCandidate && id == candidateID
		}
	}
	if rec.key != "" {
		if id, ok := q.markStartedByKey(rec.key); ok {
			return afterCandidate && id == candidateID
		}
	}
	if afterCandidate {
		q.markStartedByID(candidateID)
		return true
	}
	return false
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
