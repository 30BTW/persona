//persona:layer library
package transcript

import (
	"bufio"
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"hash/fnv"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	agytext "github.com/nwverse/persona/server/internal/node/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// MetaAppendVerifyInterval bounds how long incremental metadata appends rely on
	// bounded head/mid/tail witnesses before performing a full re-read.
	MetaAppendVerifyInterval = 10 * time.Minute

	// MetaFoldCacheMaxEntries bounds how many active conversations retain incremental
	// metadata folds in memory.
	MetaFoldCacheMaxEntries = 32

	// MetaFoldCacheMaxBytes bounds the retained heap memory footprint of metadata folds.
	MetaFoldCacheMaxBytes = 256 << 20

	// CheckpointSaveInterval and CheckpointSaveDelta throttle synchronous multi-megabyte
	// disk checkpoint writes during rapid streaming appends while preserving immediate
	// saves on cold reads and settled exports.
	CheckpointSaveInterval = 30 * time.Second
	CheckpointSaveDelta    = 1 << 20
)

// ShouldSaveCheckpoint reports whether an active agyRead should synchronously persist
// a disk checkpoint. Cold reads (zero lastSavedAt) and settled exports always save;
// rapid unverified streaming appends debounce writes until enough time or growth passes.
func ShouldSaveCheckpoint(lastSavedAt time.Time, lastSavedSize, currentSize int64, unverifiedAppend bool, now time.Time) bool {
	if lastSavedAt.IsZero() || !unverifiedAppend {
		return true
	}
	if currentSize < lastSavedSize || currentSize-lastSavedSize >= CheckpointSaveDelta {
		return true
	}
	return now.Sub(lastSavedAt) >= CheckpointSaveInterval
}

// MetaFold is an immutable metadata-only incremental parse snapshot for one transcript file.
// The underlying type stays unexported so the library adds no app-exported-record count.
type MetaFold = metaFold

type metaFold struct {
	file       os.FileInfo
	length     int
	head, tail [32]byte
	mid        [32]byte
	midOffset  int64 // -1 when head+tail already cover the whole prefix
	fold       AgyFold
	verifiedAt time.Time
	weight     int64
}

// Weight returns the estimated retained heap size of this metadata fold in bytes.
func (f *metaFold) Weight() int64 {
	if f == nil {
		return 0
	}
	return f.weight
}

// MetaFoldCache is a bounded thread-safe LRU of recent active metadata folds.
type MetaFoldCache = metaFoldCache

type metaFoldCache struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int64
	bytes      int64
	items      map[string]*list.Element
	order      list.List
	keyLocks   [32]sync.Mutex
}

// KeyLock returns a striped per-key mutex so concurrent metadata reads of the same
// conversation serialize and share the resulting fold instead of parsing in duplicate.
func (c *metaFoldCache) KeyLock(key string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return &c.keyLocks[h.Sum32()%uint32(len(c.keyLocks))]
}

// LockKey acquires key's striped mutex and returns its unlock function.
func (c *metaFoldCache) LockKey(key string) func() {
	mu := c.KeyLock(key)
	mu.Lock()
	return mu.Unlock
}

// Len returns the number of cached metadata folds.
func (c *metaFoldCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Bytes returns the total weighted bytes retained in the cache.
func (c *metaFoldCache) Bytes() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

type metaFoldItem struct {
	key  string
	fold *metaFold
}

// NewMetaFoldCache creates a bounded LRU cache for active incremental metadata folds.
func NewMetaFoldCache(maxEntries int, maxBytes int64) *MetaFoldCache {
	if maxEntries <= 0 {
		maxEntries = MetaFoldCacheMaxEntries
	}
	if maxBytes <= 0 {
		maxBytes = MetaFoldCacheMaxBytes
	}
	return &metaFoldCache{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		items:      make(map[string]*list.Element, maxEntries),
	}
}

func (c *metaFoldCache) Get(key string) *MetaFold {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.order.MoveToFront(elem)
		return elem.Value.(*metaFoldItem).fold
	}
	return nil
}

func (c *metaFoldCache) Put(key string, f *MetaFold) {
	if c == nil || f == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.bytes -= elem.Value.(*metaFoldItem).fold.weight
		c.order.Remove(elem)
		delete(c.items, key)
	}
	if f.weight > c.maxBytes {
		return
	}
	for c.order.Len() >= c.maxEntries || (c.order.Len() > 0 && c.bytes+f.weight > c.maxBytes) {
		back := c.order.Back()
		if back == nil {
			break
		}
		item := back.Value.(*metaFoldItem)
		c.bytes -= item.fold.weight
		c.order.Remove(back)
		delete(c.items, item.key)
	}
	elem := c.order.PushFront(&metaFoldItem{key: key, fold: f})
	c.items[key] = elem
	c.bytes += f.weight
}

func (c *metaFoldCache) Delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.bytes -= elem.Value.(*metaFoldItem).fold.weight
		c.order.Remove(elem)
		delete(c.items, key)
	}
}

func computeMidOffset(length int64) int64 {
	if length <= int64(2*AppendAnchor) {
		return -1
	}
	return (length - int64(AppendAnchor)) / 2
}

func metaFoldWeight(steps []AgyStep) int64 {
	weight := int64(cap(steps)) * int64(unsafe.Sizeof(AgyStep{}))
	for i := range steps {
		s := &steps[i]
		weight += int64(len(s.typ) + len(s.source) + len(s.status) +
			len(s.createdAt) + len(s.updatedAt) + len(s.content) +
			len(s.clientMsgID) + len(s.thinking) + len(s.error) +
			len(s.model) + len(s.key) + len(s.branch) + len(s.backgroundStart) +
			len(s.media))
		if s.index != nil {
			weight += 8
		}
		if s.usage != nil {
			weight += int64(unsafe.Sizeof(AgyStepUsage{}))
		}
		if s.turnError != nil {
			weight += int64(unsafe.Sizeof(AgyStepTurnError{})) +
				int64(len(s.turnError.turnError)+len(s.turnError.turnErrorKind)+
					len(s.turnError.turnErrorCode)+len(s.turnError.turnErrorResetsAt))
		}
		for _, tf := range s.truncatedFields {
			weight += 16 + int64(len(tf))
		}
		for _, tc := range s.toolCalls {
			weight += 8
			if tc != nil {
				weight += int64(unsafe.Sizeof(AgyToolCall{})) + int64(len(tc.name)) + int64(len(tc.args))
			}
		}
	}
	if weight < 1024 {
		weight = 1024
	}
	return weight
}

// slimMetaStep precomputes context byte stats and strips bulk payload fields that no
// metadata consumer (ExtractUsage, SummarizeTurn, BackgroundAt, agysubagent.Extract) reads,
// bounding real RSS across many active long conversations while keeping metadata lossless.
func slimMetaStep(step *AgyStep, prior []AgyStep) {
	typ := stepType(step.typ)
	switch typ {
	case "SYSTEM_MESSAGE":
		step.metaPrimaryBytes = transcript.SampleContextBytes(step.content)
		step.metaBytesSet = true
	case "USER_INPUT", "PLANNER_RESPONSE":
		step.metaPrimaryBytes = transcript.SampleContextBytes(step.content) + transcript.SampleContextBytes(step.thinking)
		var toolBytes int64
		for _, call := range step.toolCalls {
			if call != nil {
				toolBytes += transcript.SampleContextBytes(call.name) + transcript.SampleContextBytes(call.args)
			}
		}
		step.metaToolBytes = toolBytes
		step.metaBytesSet = true
	case "GENERIC":
		step.metaToolBytes = transcript.SampleContextBytes(firstNonEmpty(step.error, step.content))
		step.metaBytesSet = true
	}
	step.media = nil
	if step.thinking != "" {
		// Preserve non-empty thinking distinction for filterRetriedInputs without retaining the text.
		step.thinking = "x"
	}
	switch typ {
	case "PLANNER_RESPONSE":
		for _, tc := range step.toolCalls {
			if tc != nil && len(tc.args) > 512 {
				tc.args = slimMetaToolArgs(tc.name, tc.args)
			}
		}
	case "GENERIC":
		if len(step.content) > 256 && !liveStatus(step.status) && BackgroundNotice(step.content) == "" && !priorPlannerNeedsGenericContent(prior) {
			step.content = ""
		}
	}
}

func priorPlannerNeedsGenericContent(prior []AgyStep) bool {
	checked := 0
	for i := len(prior) - 1; i >= 0 && checked < 64; i-- {
		checked++
		switch stepType(prior[i].typ) {
		case "PLANNER_RESPONSE":
			for _, tc := range prior[i].toolCalls {
				if tc != nil && metaGenericToolNeedsContent(tc.name) {
					return true
				}
			}
			return false
		case "USER_INPUT", "ERROR_MESSAGE", "CHECKPOINT":
			return false
		}
	}
	return true
}

func metaGenericToolNeedsContent(name string) bool {
	base := strings.TrimPrefix(strings.TrimSpace(name), "default_api:")
	if strings.HasPrefix(base, "mcp__") {
		return true
	}
	switch base {
	case "update_steps", "todo_write", "update_plan",
		"invoke_subagent", "send_message", "manage_subagents",
		"manage_task", "schedule", "run_workflow",
		"supervision_finish", "interaction_answer", "message_react",
		"call_mcp_tool", "persona_tool_call", "persona_call":
		return true
	default:
		return false
	}
}

func slimMetaToolArgs(name string, raw json.RawMessage) json.RawMessage {
	base := strings.TrimPrefix(strings.TrimSpace(name), "default_api:")
	switch base {
	case "write_file", "write_to_file", "edit_file", "replace_file_content",
		"multi_replace_file_content", "notebook_edit", "view_file", "read_file":
	default:
		return raw
	}
	if bytes.Contains(raw, []byte("ArtifactMetadata")) {
		return raw
	}
	args, ok := agytext.DecodeToolArgs(raw)
	if !ok {
		return raw
	}
	kept := make(map[string]json.RawMessage, 2)
	for _, k := range []string{"Path", "TargetFile", "AbsolutePath", "file_path", "notebook_path", "NotebookPath"} {
		if v, exists := args[k]; exists {
			kept[k] = v
		}
	}
	if len(kept) == 0 {
		return json.RawMessage("{}")
	}
	encoded, err := json.Marshal(kept)
	if err != nil || len(encoded) >= len(raw) {
		return raw
	}
	return encoded
}

// ReadMetaExport reads rel for metadata/usage inspection. When last holds a prior fold of
// the same inode and its bounded head/mid/tail anchors still match, either the cached fold
// is reused directly (unchanged == true for unsettled same-size polls) or only the appended
// suffix is read and parsed; otherwise it falls back to a full read.
func ReadMetaExport(root *os.Root, rel string, info os.FileInfo, conversation string, last *MetaFold, verified *Parsed, now time.Time) (steps []AgyStep, next *MetaFold, completeRead, unchanged bool, err error) {
	if verified != nil && ExportReusable(info, now) && SameExport(info, verified.File()) {
		return verified.Fold().Steps(), last, verified.Length() > 0 && int64(verified.Length()) == info.Size(), false, nil
	}
	if last != nil && last.length > 0 && os.SameFile(info, last.file) && info.Size() >= int64(last.length) &&
		!info.ModTime().Before(last.file.ModTime()) && now.Sub(last.verifiedAt) < MetaAppendVerifyInterval {
		// When file size has not grown past last.file.Size(), require exact SameExport
		// (inode + size + mtime + ctime) so same-size in-place rewrites immediately fall
		// back to a full read even within the same second or with a restored mtime.
		if info.Size() > last.file.Size() || SameExport(info, last.file) {
			if incSteps, incNext, incComplete, incUnchanged, ok := readMetaAppend(root, rel, info, last); ok {
				return incSteps, incNext, incComplete, incUnchanged, nil
			}
		}
	}
	raw, err := root.ReadFile(rel)
	if err != nil {
		return nil, nil, false, false, err
	}
	end := bytes.LastIndexByte(raw, '\n') + 1
	completeRead = end > 0 && end == len(raw) && int64(end) == info.Size()
	if verified != nil && verified.Length() == end && sha256.Sum256(raw[:end]) == verified.DigestSum() {
		return verified.Fold().Steps(), last, completeRead, false, nil
	}
	f := AgyFold{conversation: conversation}
	f.addWithMode(raw[:end], true)
	midOffset := computeMidOffset(int64(end))
	var midSum [32]byte
	if midOffset >= 0 {
		midSum = sha256.Sum256(raw[midOffset : midOffset+int64(AppendAnchor)])
	}
	next = &metaFold{
		file:       info,
		length:     end,
		head:       sha256.Sum256(raw[:min(end, AppendAnchor)]),
		tail:       sha256.Sum256(raw[max(0, end-AppendAnchor):end]),
		mid:        midSum,
		midOffset:  midOffset,
		fold:       f,
		verifiedAt: now,
		weight:     metaFoldWeight(f.steps),
	}
	return f.steps, next, completeRead, false, nil
}

func readMetaAppend(root *os.Root, rel string, info os.FileInfo, last *metaFold) ([]AgyStep, *metaFold, bool, bool, bool) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, false, false, false
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || !SameExport(info, before) {
		return nil, nil, false, false, false
	}
	anchor := min(last.length, AppendAnchor)
	head, err := agytext.ReadAt(f, 0, int64(anchor))
	if err != nil || sha256.Sum256(head) != last.head {
		return nil, nil, false, false, false
	}
	if last.midOffset >= 0 {
		mid, err := agytext.ReadAt(f, last.midOffset, last.midOffset+int64(AppendAnchor))
		if err != nil || len(mid) != AppendAnchor || sha256.Sum256(mid) != last.mid {
			return nil, nil, false, false, false
		}
	}
	raw, err := agytext.ReadAt(f, int64(last.length-anchor), info.Size())
	if err != nil || len(raw) < anchor || sha256.Sum256(raw[:anchor]) != last.tail {
		return nil, nil, false, false, false
	}
	appended := raw[anchor:]
	addEnd := bytes.LastIndexByte(appended, '\n') + 1
	nextLength := last.length + addEnd
	nextMid := last.mid
	nextMidOffset := last.midOffset
	if nextMidOffset < 0 && nextLength > 2*AppendAnchor {
		mo := computeMidOffset(int64(nextLength))
		mid, err := agytext.ReadAt(f, mo, mo+int64(AppendAnchor))
		if err != nil || len(mid) != AppendAnchor {
			return nil, nil, false, false, false
		}
		nextMid = sha256.Sum256(mid)
		nextMidOffset = mo
	}
	after, err := f.Stat()
	if err != nil || !SameExport(info, after) {
		return nil, nil, false, false, false
	}
	if addEnd == 0 && SameExport(info, last.file) {
		completeRead := last.length > 0 && int64(last.length) == info.Size()
		return last.fold.steps, last, completeRead, true, true
	}
	next := &metaFold{
		file:       info,
		length:     nextLength,
		head:       last.head,
		tail:       last.tail,
		mid:        nextMid,
		midOffset:  nextMidOffset,
		fold:       last.fold,
		verifiedAt: last.verifiedAt,
		weight:     last.weight,
	}
	if addEnd > 0 {
		next.fold.SetSteps(slices.Clone(last.fold.Steps()))
		next.fold.addWithMode(appended[:addEnd], true)
		lastLine := anchor + addEnd
		next.tail = sha256.Sum256(raw[max(0, lastLine-AppendAnchor):lastLine])
		if last.length < AppendAnchor {
			next.head = sha256.Sum256(raw[:min(lastLine, AppendAnchor)])
		}
		next.weight = metaFoldWeight(next.fold.steps)
	}
	completeRead := next.length > 0 && int64(next.length) == info.Size()
	return next.fold.steps, next, completeRead, false, true
}

// FullInputState caches the restored full content of a single truncated USER_INPUT step
// together with bounded anchor witnesses on transcript_full.jsonl.
type FullInputState = fullInputState

type fullInputState struct {
	file          os.FileInfo
	scannedEnd    int64
	head, tail    [32]byte
	mid           [32]byte
	midOffset     int64 // -1 when head+tail already cover scannedEnd
	verifiedAt    time.Time
	unverified    bool
	targetSeq     int
	targetCreated string
	targetPreview string
	targetSource  string
	targetStatus  string
	targetMsgID   string
	restored      bool
	content       string
}

// Unchanged reports whether transcript_full.jsonl matches this cached state without
// requiring a rescan (including anchor-verified unsettled same-size polls). An unverified
// append returns false once ExportReusable becomes true so settled re-verification still runs.
func (s *fullInputState) Unchanged(root *os.Root, fullInfo os.FileInfo, now time.Time) bool {
	if s == nil {
		return fullInfo == nil
	}
	if fullInfo == nil || !SameExport(fullInfo, s.file) {
		return false
	}
	if ExportReusable(fullInfo, now) {
		return !s.unverified
	}
	return s.scannedEnd > 0 && now.Sub(s.verifiedAt) < MetaAppendVerifyInterval && verifyFullInputAnchors(root, fullInfo, s)
}

func (s *fullInputState) matchesTarget(step *AgyStep) bool {
	if s == nil || step == nil {
		return false
	}
	return s.targetSeq == step.Seq() &&
		s.targetCreated == step.CreatedAt() &&
		s.targetPreview == step.Content() &&
		s.targetSource == stepSource(step.Source()) &&
		s.targetStatus == stepStatus(step.Status()) &&
		s.targetMsgID == step.ClientMsgID()
}

func applyRestoredContent(target *AgyStep, content string) {
	target.SetContent(content)
	target.SetTruncatedFields(slices.DeleteFunc(slices.Clone(target.TruncatedFields()), func(f string) bool {
		return f == "content"
	}))
}

// RestoreTurnInputFromFull restores a single truncated USER_INPUT step from transcript_full.jsonl
// with the exact same validation rules as RestoreFullText, avoiding full-file reads and full-JSONL
// decoding on active appends by caching the restored step and scanning only appended bytes.
func RestoreTurnInputFromFull(root *os.Root, fullInfo os.FileInfo, conversation string, target *AgyStep, verifiedFull *Parsed, cached *FullInputState, now time.Time) (*FullInputState, bool) {
	if root == nil || fullInfo == nil || !fullInfo.Mode().IsRegular() || target == nil {
		return nil, false
	}
	origPreview := target.Content()
	if verifiedFull != nil && ExportReusable(fullInfo, now) && SameExport(fullInfo, verifiedFull.File()) {
		one := []AgyStep{*target}
		one[0].SetTruncatedFields(slices.Clone(target.TruncatedFields()))
		ok := RestoreFullText(one, verifiedFull.Fold().Steps(), nil)
		if ok {
			applyRestoredContent(target, one[0].Content())
		}
		return &fullInputState{
			file:          fullInfo,
			scannedEnd:    int64(verifiedFull.Length()),
			head:          verifiedFull.head,
			tail:          verifiedFull.tail,
			midOffset:     -1,
			verifiedAt:    now,
			unverified:    false,
			targetSeq:     target.Seq(),
			targetCreated: target.CreatedAt(),
			targetPreview: origPreview,
			targetSource:  stepSource(target.Source()),
			targetStatus:  stepStatus(target.Status()),
			targetMsgID:   target.ClientMsgID(),
			restored:      ok,
			content:       one[0].Content(),
		}, ok
	}

	if cached != nil && cached.matchesTarget(target) {
		if !cached.unverified && SameExport(fullInfo, cached.file) && ExportReusable(fullInfo, now) {
			if cached.restored {
				applyRestoredContent(target, cached.content)
			}
			return cached, cached.restored
		}
		if cached.scannedEnd > 0 && os.SameFile(fullInfo, cached.file) && fullInfo.Size() >= cached.scannedEnd &&
			!fullInfo.ModTime().Before(cached.file.ModTime()) && now.Sub(cached.verifiedAt) < MetaAppendVerifyInterval {
			if fullInfo.Size() > cached.file.Size() {
				if next, ok := extendFullInputState(root, fullInfo, cached); ok {
					if next.restored {
						applyRestoredContent(target, next.content)
					}
					return next, next.restored
				}
			} else if SameExport(fullInfo, cached.file) && !ExportReusable(fullInfo, now) {
				if verifyFullInputAnchors(root, fullInfo, cached) {
					if cached.restored {
						applyRestoredContent(target, cached.content)
					}
					return cached, cached.restored
				}
			}
		}
	}

	return scanFullInputFromDisk(root, fullInfo, conversation, target, origPreview, now)
}

// PrepareTurnSteps restores a truncated final USER_INPUT step from transcript_full.jsonl
// when rel is not already the full export so SummarizeTurn inspects the real prompt text.
func PrepareTurnSteps(root *os.Root, rel, conversation string, steps []AgyStep, verifiedFull *Parsed, prevFull *FullInputState, now time.Time) (turnSteps []AgyStep, needsFull bool, fullInfo os.FileInfo, fullState *FullInputState) {
	if rel == FullTranscriptPath {
		return steps, false, nil, nil
	}
	i := TruncatedTurnInput(steps)
	if i < 0 {
		return steps, false, nil, nil
	}
	turnSteps = slices.Clone(steps)
	turnSteps[i].SetTruncatedFields([]string{"content"})
	fullInfo, _ = root.Lstat(FullTranscriptPath)
	fullState, restored := RestoreTurnInputFromFull(root, fullInfo, conversation, &turnSteps[i], verifiedFull, prevFull, now)
	if fullInfo != nil && fullState == nil {
		fullInfo = nil // Retry a failed read even if the file is unchanged.
	}
	if !restored {
		turnSteps[i].SetContent("") // Never verify a digest of the preview.
	}
	return turnSteps, true, fullInfo, fullState
}

func verifyFullInputAnchors(root *os.Root, fullInfo os.FileInfo, cached *fullInputState) bool {
	f, err := root.Open(FullTranscriptPath)
	if err != nil {
		return false
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || !SameExport(fullInfo, before) {
		return false
	}
	anchor := min(cached.scannedEnd, int64(AppendAnchor))
	head, err := agytext.ReadAt(f, 0, anchor)
	if err != nil || sha256.Sum256(head) != cached.head {
		return false
	}
	if cached.midOffset >= 0 {
		mid, err := agytext.ReadAt(f, cached.midOffset, cached.midOffset+int64(AppendAnchor))
		if err != nil || len(mid) != AppendAnchor || sha256.Sum256(mid) != cached.mid {
			return false
		}
	}
	tail, err := agytext.ReadAt(f, cached.scannedEnd-anchor, cached.scannedEnd)
	if err != nil || int64(len(tail)) != anchor || sha256.Sum256(tail) != cached.tail {
		return false
	}
	after, err := f.Stat()
	return err == nil && SameExport(fullInfo, after)
}

func extendFullInputState(root *os.Root, fullInfo os.FileInfo, cached *fullInputState) (*fullInputState, bool) {
	f, err := root.Open(FullTranscriptPath)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || !SameExport(fullInfo, before) {
		return nil, false
	}
	anchor := min(cached.scannedEnd, int64(AppendAnchor))
	head, err := agytext.ReadAt(f, 0, anchor)
	if err != nil || sha256.Sum256(head) != cached.head {
		return nil, false
	}
	if cached.midOffset >= 0 {
		mid, err := agytext.ReadAt(f, cached.midOffset, cached.midOffset+int64(AppendAnchor))
		if err != nil || len(mid) != AppendAnchor || sha256.Sum256(mid) != cached.mid {
			return nil, false
		}
	}
	raw, err := agytext.ReadAt(f, cached.scannedEnd-anchor, fullInfo.Size())
	if err != nil || int64(len(raw)) < anchor || sha256.Sum256(raw[:anchor]) != cached.tail {
		return nil, false
	}
	appended := raw[anchor:]
	addEnd := bytes.LastIndexByte(appended, '\n') + 1
	nextScannedEnd := cached.scannedEnd + int64(addEnd)
	nextMid := cached.mid
	nextMidOffset := cached.midOffset
	if nextMidOffset < 0 && nextScannedEnd > int64(2*AppendAnchor) {
		mo := computeMidOffset(nextScannedEnd)
		mid, err := agytext.ReadAt(f, mo, mo+int64(AppendAnchor))
		if err != nil || len(mid) != AppendAnchor {
			return nil, false
		}
		nextMid = sha256.Sum256(mid)
		nextMidOffset = mo
	}
	after, err := f.Stat()
	if err != nil || !SameExport(fullInfo, after) {
		return nil, false
	}
	targetIdx := cached.targetSeq - 1
	for line := range bytes.SplitSeq(appended[:addEnd], []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		idx, hasIdx := parseTopLevelStepIndex(line)
		if !hasIdx || idx <= targetIdx {
			// A rewind, missing step_index, or update to targetSeq requires a full rescan.
			return nil, false
		}
	}
	next := *cached
	next.file = fullInfo
	next.scannedEnd = nextScannedEnd
	next.mid = nextMid
	next.midOffset = nextMidOffset
	next.unverified = true
	if addEnd > 0 {
		lastLine := int(anchor) + addEnd
		next.tail = sha256.Sum256(raw[max(0, lastLine-AppendAnchor):lastLine])
		if cached.scannedEnd < int64(AppendAnchor) {
			next.head = sha256.Sum256(raw[:min(lastLine, AppendAnchor)])
		}
	}
	return &next, true
}

func scanFullInputFromDisk(root *os.Root, fullInfo os.FileInfo, conversation string, target *AgyStep, origPreview string, now time.Time) (*fullInputState, bool) {
	f, err := root.Open(FullTranscriptPath)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || !SameExport(fullInfo, before) {
		return nil, false
	}

	targetIdx := target.Seq() - 1
	br := bufio.NewReaderSize(f, 64<<10)
	var headBuf []byte
	tailRing := make([]byte, 0, AppendAnchor*2)
	var completeEnd int64
	var matched *AgyStep
	needFullFold := false

	for {
		line, readErr := br.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return nil, false
		}
		if len(line) > 0 && line[len(line)-1] == '\n' {
			completeEnd += int64(len(line))
			if len(headBuf) < AppendAnchor {
				take := min(len(line), AppendAnchor-len(headBuf))
				headBuf = append(headBuf, line[:take]...)
			}
			if len(line) >= AppendAnchor {
				tailRing = append(tailRing[:0], line[len(line)-AppendAnchor:]...)
			} else {
				tailRing = append(tailRing, line...)
				if len(tailRing) > AppendAnchor*2 {
					copy(tailRing, tailRing[len(tailRing)-AppendAnchor:])
					tailRing = tailRing[:AppendAnchor]
				}
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				idx, hasIdx := parseTopLevelStepIndex(trimmed)
				if !hasIdx {
					needFullFold = true
					break
				}
				if matched != nil && idx < targetIdx {
					needFullFold = true
					break
				}
				if idx == targetIdx {
					if bytes.Contains(trimmed, []byte("USER_INPUT")) {
						var step AgyStep
						if json.Unmarshal(trimmed, &step) == nil {
							step.seq = idx + 1
							if stepType(step.typ) == "USER_INPUT" {
								matched = &step
							} else if matched != nil {
								needFullFold = true
								break
							}
						}
					} else if matched != nil {
						needFullFold = true
						break
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
	}

	after, err := f.Stat()
	if err != nil || !SameExport(fullInfo, after) {
		return nil, false
	}

	one := []AgyStep{*target}
	one[0].SetTruncatedFields(slices.Clone(target.TruncatedFields()))
	restored := false
	var headSum, tailSum, midSum [32]byte
	midOffset := int64(-1)
	if needFullFold {
		raw, err := agytext.ReadAt(f, 0, fullInfo.Size())
		if err != nil {
			return nil, false
		}
		afterFull, err := f.Stat()
		if err != nil || !SameExport(fullInfo, afterFull) {
			return nil, false
		}
		end := bytes.LastIndexByte(raw, '\n') + 1
		completeEnd = int64(end)
		headSum = sha256.Sum256(raw[:min(end, AppendAnchor)])
		tailSum = sha256.Sum256(raw[max(0, end-AppendAnchor):end])
		if midOffset = computeMidOffset(completeEnd); midOffset >= 0 {
			midSum = sha256.Sum256(raw[midOffset : midOffset+int64(AppendAnchor)])
		}
		fullSteps := ParseStepsMeta(raw[:end], conversation)
		restored = RestoreFullText(one, fullSteps, nil)
	} else {
		headSum = sha256.Sum256(headBuf)
		if len(tailRing) > AppendAnchor {
			tailRing = tailRing[len(tailRing)-AppendAnchor:]
		}
		tailSum = sha256.Sum256(tailRing)
		if mo := computeMidOffset(completeEnd); mo >= 0 {
			if mid, err := agytext.ReadAt(f, mo, mo+int64(AppendAnchor)); err == nil && len(mid) == AppendAnchor {
				afterMid, statErr := f.Stat()
				if statErr != nil || !SameExport(fullInfo, afterMid) {
					return nil, false
				}
				midOffset = mo
				midSum = sha256.Sum256(mid)
			}
		}
		if matched != nil {
			restored = RestoreFullText(one, []AgyStep{*matched}, nil)
		}
	}
	if restored {
		applyRestoredContent(target, one[0].Content())
	}
	return &fullInputState{
		file:          fullInfo,
		scannedEnd:    completeEnd,
		head:          headSum,
		tail:          tailSum,
		mid:           midSum,
		midOffset:     midOffset,
		verifiedAt:    now,
		unverified:    false,
		targetSeq:     target.Seq(),
		targetCreated: target.CreatedAt(),
		targetPreview: origPreview,
		targetSource:  stepSource(target.Source()),
		targetStatus:  stepStatus(target.Status()),
		targetMsgID:   target.ClientMsgID(),
		restored:      restored,
		content:       one[0].Content(),
	}, restored
}

// parseTopLevelStepIndex extracts a non-negative integer top-level "step_index" field
// from a JSON object line without allocating or decoding the rest of the object.
func parseTopLevelStepIndex(line []byte) (int, bool) {
	i := skipJSONWS(line, 0)
	if i >= len(line) || line[i] != '{' {
		return 0, false
	}
	i++
	for {
		i = skipJSONWS(line, i)
		if i >= len(line) || line[i] == '}' {
			return 0, false
		}
		if line[i] != '"' {
			return 0, false
		}
		keyStart := i + 1
		keyEnd, escaped, ok := scanJSONString(line, i)
		if !ok {
			return 0, false
		}
		i = skipJSONWS(line, keyEnd+1)
		if i >= len(line) || line[i] != ':' {
			return 0, false
		}
		i = skipJSONWS(line, i+1)
		if !escaped && bytes.Equal(line[keyStart:keyEnd], []byte("step_index")) {
			return parseJSONNonNegInt(line, i)
		}
		i, ok = skipJSONValue(line, i)
		if !ok {
			return 0, false
		}
		i = skipJSONWS(line, i)
		if i >= len(line) {
			return 0, false
		}
		if line[i] == ',' {
			i++
			continue
		}
		return 0, false
	}
}

func skipJSONWS(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	return i
}

// scanJSONString expects b[i] == '"' and returns the index of the closing quote.
func scanJSONString(b []byte, i int) (end int, escaped bool, ok bool) {
	i++
	for i < len(b) {
		c := b[i]
		if c == '"' {
			return i, escaped, true
		}
		if c == '\\' {
			escaped = true
			i += 2
			continue
		}
		i++
	}
	return 0, false, false
}

func parseJSONNonNegInt(b []byte, i int) (int, bool) {
	if i >= len(b) || b[i] < '0' || b[i] > '9' {
		return 0, false
	}
	n := 0
	for i < len(b) && b[i] >= '0' && b[i] <= '9' {
		n = n*10 + int(b[i]-'0')
		if n < 0 {
			return 0, false
		}
		i++
	}
	if i < len(b) && (b[i] == '.' || b[i] == 'e' || b[i] == 'E') {
		return 0, false
	}
	return n, true
}

func skipJSONValue(b []byte, i int) (int, bool) {
	if i >= len(b) {
		return 0, false
	}
	switch b[i] {
	case '"':
		end, _, ok := scanJSONString(b, i)
		if !ok {
			return 0, false
		}
		return end + 1, true
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				end, _, ok := scanJSONString(b, i)
				if !ok {
					return 0, false
				}
				i = end + 1
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
			i++
		}
		return 0, false
	default:
		for i < len(b) && b[i] != ',' && b[i] != '}' && b[i] != ']' && b[i] != ' ' && b[i] != '\t' && b[i] != '\r' && b[i] != '\n' {
			i++
		}
		return i, true
	}
}
