package history

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"
)

// ExtractDoneRecord is one durable "extraction complete" marker in
// history/extract-done.jsonl. It is deliberately separate from the queue
// lifecycle (queue.jsonl enqueued/acked/skipped = collection/scheduling
// progress): the done marker records that daily contract extraction for this
// (chat, day, fingerprint) has an archived raw answer and a projection result.
//
// The marker is the history executor's Done-key cache: a later run (or a zero-model rule
// replay) finds it, streams the archived RawEntry back out of the monthly
// gzip archive and re-projects/re-settles without any model call. The queue
// item is Acked only after the pilot/active sink commit succeeds; in shadow
// mode the marker and archive are written but the queue stays pending.
type ExtractDoneRecord struct {
	// Key is QueueKey(Chat, Day, Fingerprint), the stable Done identity.
	Key         string `json:"key"`
	Chat        string `json:"chat"`
	Day         string `json:"day"`
	Fingerprint string `json:"fingerprint"`
	Batch       string `json:"batch,omitempty"`
	// Mode is the executor mode that produced the marker (shadow|pilot|active).
	Mode string `json:"mode"`
	// Prompt is the daily contract prompt version used for the extraction this
	// marker records. Optional/omitempty so pre-E2 markers decode empty.
	Prompt string `json:"prompt,omitempty"`
	At     string `json:"at"`
	// ExtractAt is the immutable extraction-batch timestamp matching RawEntry.At
	// from the original fresh extraction. Mode-switch replays update At without
	// overwriting ExtractAt so peer-pack recovery remains stable across mode
	// transitions (R5-P0-1). Legacy records without ExtractAt fall back to At.
	ExtractAt string `json:"extract_at,omitempty"`
	// Month is the YYYY-MM archive month.
	Month string `json:"month"`
	// ArchiveKey is RawEntry.Key inside the monthly archive.
	ArchiveKey string `json:"archive_key"`
	// ArchiveDigest binds this done marker to the exact RawEntry revision
	// (ArchiveDigest(rawEntry)) written by the same extraction so an older done
	// marker can never vouch for a later uncommitted RawEntry appended under the
	// same ArchiveKey (R3-P0-1).
	ArchiveDigest   string `json:"archive_digest,omitempty"`
	AnswerBytes     int    `json:"answer_bytes"`
	Observations    int    `json:"observations"`
	Facts           int    `json:"facts,omitempty"`
	NonRealFiltered int    `json:"non_real_filtered,omitempty"`
	Entries         int    `json:"entries"`
	Slots           int    `json:"slots"`
	// ModelCalls is 1 for a fresh extraction, 0 when the marker was satisfied
	// from an archived answer (replay).
	ModelCalls int  `json:"model_calls"`
	Replayed   bool `json:"replayed,omitempty"`
	// PrivacyGuard is a hash of the privacy-keyword/blocked-sender lists used
	// for a fresh filtered extraction. Empty marks a legacy or unfiltered
	// answer. It contains no configured words and lets a later round distinguish
	// a safe filtered archive from one that may include now-excluded text.
	PrivacyGuard string `json:"privacy_guard,omitempty"`
	// InputHasContext marks that the fresh extraction request included resolved
	// chat/speaker metadata (ChatName, Owner, Known, or per-line Who). Legacy
	// done records decode false (omitempty keeps legacy wire bytes unchanged) so
	// policy-change replay distinguishes metadata-bearing archives from legacy
	// archives that never sent display names or entity metadata.
	InputHasContext bool `json:"input_has_context,omitempty"`
	// SourceDays mirrors RawEntry.SourceDays (all contributing calendar days of a
	// composite pack or cross-day verified entry) so replay privacy guards check
	// every contributing day fail-closed.
	SourceDays []string `json:"source_days,omitempty"`
	// SourceDayFingerprints maps each contributing calendar day in SourceDays to
	// its extraction-time canonical SHA-256 content fingerprint so policy-change
	// replays fail closed if any contributing day drifted after editing (P0-2).
	SourceDayFingerprints map[string]string `json:"source_day_fingerprints,omitempty"`
	// ViaDailyPipeline marks that this extraction was verified through the shared
	// daily pipeline and archived its verified projection.
	ViaDailyPipeline bool `json:"via_daily_pipeline,omitempty"`
}

// ExtractDoneStore is the append-only extraction-done log with a folded
// latest-per-key index. Like TypedQueue it reloads when the file changes
// externally and serializes appends through the underlying log mutex.
type ExtractDoneStore struct {
	log *AppendOnlyLog
	mu  sync.Mutex

	cache   map[string]ExtractDoneRecord
	cacheOK bool
}

// NewExtractDoneStore wraps an extract-done.jsonl log.
func NewExtractDoneStore(log *AppendOnlyLog) *ExtractDoneStore {
	return &ExtractDoneStore{log: log}
}

// ExtractDoneLog returns the Store's extraction-done log primitive.
func (s *Store) ExtractDoneLog() *AppendOnlyLog {
	return NewAppendOnlyLog(s.Path("extract-done.jsonl"))
}

// ExtractDone opens the cached-style done store for the Store. A fresh store
// per run is fine: the log is durable and the index is rebuilt on first use.
func (s *Store) ExtractDone() *ExtractDoneStore {
	return NewExtractDoneStore(s.ExtractDoneLog())
}

// Append persists one done marker and updates the folded index.
func (d *ExtractDoneStore) Append(rec ExtractDoneRecord) error {
	return d.AppendBatch([]ExtractDoneRecord{rec})
}

// AppendBatch persists one or more done markers atomically in a single
// contiguous log write+fsync (with truncate rollback on failure) and updates
// the folded index only after durable sync succeeds (R4-P0-2).
func (d *ExtractDoneStore) AppendBatch(recs []ExtractDoneRecord) error {
	if len(recs) == 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return err
	}
	normRecs := make([]ExtractDoneRecord, len(recs))
	lines := make([][]byte, len(recs))
	for i, rec := range recs {
		if rec.Key == "" {
			rec.Key = QueueKey(rec.Chat, rec.Day, rec.Fingerprint)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(rec); err != nil {
			return err
		}
		normRecs[i] = rec
		lines[i] = bytes.TrimRight(buf.Bytes(), "\n")
	}
	if err := d.log.AppendLines(lines); err != nil {
		return err
	}
	if d.cache == nil {
		d.cache = map[string]ExtractDoneRecord{}
	}
	for _, rec := range normRecs {
		d.cache[rec.Key] = rec
	}
	d.cacheOK = true
	return nil
}

// EffectiveExtractAt returns the immutable extraction-batch timestamp for r,
// falling back to At for legacy done records written before ExtractAt existed.
func (r ExtractDoneRecord) EffectiveExtractAt() string {
	if r.ExtractAt != "" {
		return r.ExtractAt
	}
	return r.At
}

// PeerRecordsForDay returns committed ExtractDoneRecords of the same chat
// whose multi-day pack SourceDays/SourceDayFingerprints cover (day, fp),
// ordered newest-first by EffectiveExtractAt. Used as defense-in-depth recovery
// when a crash persisted a peer day's done marker in a multi-day pack before
// this day's own done marker was written (R4-P0-2 & R5-P0-1).
func (d *ExtractDoneStore) PeerRecordsForDay(chat, day, fp string) ([]ExtractDoneRecord, error) {
	if chat == "" || day == "" || fp == "" {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return nil, err
	}
	var out []ExtractDoneRecord
	for _, rec := range d.cache {
		if rec.Chat != chat || rec.Day == day || len(rec.SourceDays) <= 1 {
			continue
		}
		if !slices.Contains(rec.SourceDays, day) {
			continue
		}
		if rec.SourceDayFingerprints[day] != fp {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		ei, ej := out[i].EffectiveExtractAt(), out[j].EffectiveExtractAt()
		if ei != ej {
			return ei > ej
		}
		return out[i].Key > out[j].Key
	})
	return out, nil
}

// loadLocked folds the whole log into the latest record per key.
func (d *ExtractDoneStore) loadLocked() error {
	if d.cacheOK {
		return nil
	}
	d.cache = map[string]ExtractDoneRecord{}
	err := d.log.Stream(func(line []byte) error {
		var rec ExtractDoneRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			// A torn tail is repaired by the caller's RepairTornTail pass; a
			// single unreadable line must not hide every done marker.
			return nil
		}
		if rec.Key == "" {
			rec.Key = QueueKey(rec.Chat, rec.Day, rec.Fingerprint)
		}
		d.cache[rec.Key] = rec
		return nil
	})
	if err != nil {
		return err
	}
	d.cacheOK = true
	return nil
}

// Latest returns the newest done marker for a queue identity. The boolean is
// false when the unit has no extraction marker yet.
func (d *ExtractDoneStore) Latest(chat, day, fingerprint string) (ExtractDoneRecord, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return ExtractDoneRecord{}, false, err
	}
	rec, ok := d.cache[QueueKey(chat, day, fingerprint)]
	return rec, ok, nil
}

// Has reports whether a done marker exists for the key.
func (d *ExtractDoneStore) Has(key string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return false, err
	}
	_, ok := d.cache[key]
	return ok, nil
}

// Count returns the number of distinct done keys (not log lines).
func (d *ExtractDoneStore) Count() (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return 0, err
	}
	return len(d.cache), nil
}

// Keys returns the sorted distinct done keys (deterministic for reports).
func (d *ExtractDoneStore) Keys() ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.loadLocked(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(d.cache))
	for k := range d.cache {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// RepairTornTail self-heals a partial final append.
func (d *ExtractDoneStore) RepairTornTail() (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	repaired, err := d.log.RepairTornTail()
	d.cacheOK = false
	d.cache = nil
	return repaired, err
}

// ArchiveKeyFor builds the deterministic RawEntry.Key for one queue unit.
// The key is a JSON field only (never a filesystem path), so chat ids with
// separators are safe.
func ArchiveKeyFor(chat, day, fingerprint string) string {
	fp := strings.TrimSpace(fingerprint)
	if len(fp) > 16 {
		fp = fp[:16]
	}
	return "h3/" + chat + "/" + day + "#" + fp
}
