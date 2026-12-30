//persona:layer library
package transcript

import (
	"bufio"
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	agytext "github.com/nwverse/persona/server/internal/node/agentexec/agy/agyfulltext"
)

const (
	// MetaAppendVerifyInterval bounds how long incremental metadata appends rely on
	// bounded head/tail witnesses before performing a full re-read.
	MetaAppendVerifyInterval = 30 * time.Second

	// MetaFoldCacheMaxEntries bounds how many active conversations retain incremental
	// metadata folds in memory.
	MetaFoldCacheMaxEntries = 16

	// MetaFoldCacheMaxBytes bounds the estimated memory footprint of retained metadata folds.
	MetaFoldCacheMaxBytes = 128 << 20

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
	fold       AgyFold
	verifiedAt time.Time
	weight     int64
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

func estimateMetaFoldWeight(info os.FileInfo, steps int) int64 {
	var sz int64
	if info != nil {
		sz = info.Size()
	}
	return sz + 512*int64(steps)
}

// ReadMetaExport reads rel for metadata/usage inspection. When last holds a prior fold of
// the same growing inode and its bounded head/tail anchors still match, only the appended
// suffix is read and parsed; otherwise it falls back to a full read.
func ReadMetaExport(root *os.Root, rel string, info os.FileInfo, conversation string, last *MetaFold, verified *Parsed, now time.Time) (steps []AgyStep, next *MetaFold, completeRead bool, err error) {
	if verified != nil && ExportReusable(info, now) && SameExport(info, verified.File()) {
		return verified.Fold().Steps(), last, verified.Length() > 0 && int64(verified.Length()) == info.Size(), nil
	}
	if last != nil && last.length > 0 && os.SameFile(info, last.file) && info.Size() > int64(last.length) &&
		!info.ModTime().Before(last.file.ModTime()) && now.Sub(last.verifiedAt) < MetaAppendVerifyInterval {
		if incSteps, incNext, incComplete, ok := readMetaAppend(root, rel, info, last); ok {
			return incSteps, incNext, incComplete, nil
		}
	}
	raw, err := root.ReadFile(rel)
	if err != nil {
		return nil, nil, false, err
	}
	end := bytes.LastIndexByte(raw, '\n') + 1
	completeRead = end > 0 && end == len(raw) && int64(end) == info.Size()
	if verified != nil && verified.Length() == end && sha256.Sum256(raw[:end]) == verified.DigestSum() {
		return verified.Fold().Steps(), last, completeRead, nil
	}
	f := AgyFold{conversation: conversation}
	f.addWithMode(raw[:end], true)
	next = &metaFold{
		file:       info,
		length:     end,
		head:       sha256.Sum256(raw[:min(end, AppendAnchor)]),
		tail:       sha256.Sum256(raw[max(0, end-AppendAnchor):end]),
		fold:       f,
		verifiedAt: now,
		weight:     estimateMetaFoldWeight(info, len(f.steps)),
	}
	return f.steps, next, completeRead, nil
}

func readMetaAppend(root *os.Root, rel string, info os.FileInfo, last *metaFold) ([]AgyStep, *metaFold, bool, bool) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, false, false
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || !SameExport(info, before) {
		return nil, nil, false, false
	}
	anchor := min(last.length, AppendAnchor)
	head, err := agytext.ReadAt(f, 0, int64(anchor))
	if err != nil || sha256.Sum256(head) != last.head {
		return nil, nil, false, false
	}
	raw, err := agytext.ReadAt(f, int64(last.length-anchor), info.Size())
	if err != nil || len(raw) < anchor || sha256.Sum256(raw[:anchor]) != last.tail {
		return nil, nil, false, false
	}
	after, err := f.Stat()
	if err != nil || !SameExport(info, after) {
		return nil, nil, false, false
	}
	appended := raw[anchor:]
	addEnd := bytes.LastIndexByte(appended, '\n') + 1
	next := &metaFold{
		file:       info,
		length:     last.length + addEnd,
		head:       last.head,
		tail:       last.tail,
		fold:       last.fold,
		verifiedAt: last.verifiedAt,
	}
	if addEnd > 0 {
		next.fold.SetSteps(slices.Clone(last.fold.Steps()))
		next.fold.addWithMode(appended[:addEnd], true)
		lastLine := anchor + addEnd
		next.tail = sha256.Sum256(raw[max(0, lastLine-AppendAnchor):lastLine])
		if last.length < AppendAnchor {
			next.head = sha256.Sum256(raw[:min(lastLine, AppendAnchor)])
		}
	}
	next.weight = estimateMetaFoldWeight(info, len(next.fold.steps))
	completeRead := next.length > 0 && int64(next.length) == info.Size()
	return next.fold.steps, next, completeRead, true
}

// FullInputState caches the restored full content of a single truncated USER_INPUT step
// together with bounded anchor witnesses on transcript_full.jsonl.
type FullInputState = fullInputState

type fullInputState struct {
	file          os.FileInfo
	scannedEnd    int64
	head, tail    [32]byte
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
		if cached.scannedEnd > 0 && os.SameFile(fullInfo, cached.file) && fullInfo.Size() > cached.scannedEnd &&
			!fullInfo.ModTime().Before(cached.file.ModTime()) && now.Sub(cached.verifiedAt) < MetaAppendVerifyInterval {
			if next, ok := extendFullInputState(root, fullInfo, cached); ok {
				if next.restored {
					applyRestoredContent(target, next.content)
				}
				return next, next.restored
			}
		}
	}

	return scanFullInputFromDisk(root, fullInfo, conversation, target, origPreview, now)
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
	raw, err := agytext.ReadAt(f, cached.scannedEnd-anchor, fullInfo.Size())
	if err != nil || int64(len(raw)) < anchor || sha256.Sum256(raw[:anchor]) != cached.tail {
		return nil, false
	}
	after, err := f.Stat()
	if err != nil || !SameExport(fullInfo, after) {
		return nil, false
	}
	appended := raw[anchor:]
	addEnd := bytes.LastIndexByte(appended, '\n') + 1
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
	next.scannedEnd = cached.scannedEnd + int64(addEnd)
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
	var headSum, tailSum [32]byte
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
		fullSteps := ParseStepsMeta(raw[:end], conversation)
		restored = RestoreFullText(one, fullSteps, nil)
	} else {
		headSum = sha256.Sum256(headBuf)
		if len(tailRing) > AppendAnchor {
			tailRing = tailRing[len(tailRing)-AppendAnchor:]
		}
		tailSum = sha256.Sum256(tailRing)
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
