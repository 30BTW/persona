package resident

import (
	"bytes"
	"cmp"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

const (
	maxDirtyStates = 2048
	maxFoundDirs   = 512
)

// DirtyRecord is one unconfirmed session-state snapshot retained across reconnects.
type DirtyRecord struct {
	session string
	version uint64
	payload []byte
	resyncs uint8
}

func (r DirtyRecord) Session() string { return r.session }
func (r DirtyRecord) Version() uint64 { return r.version }
func (r DirtyRecord) Payload() []byte { return bytes.Clone(r.payload) }

// StateDirty tracks unconfirmed session-state writes and discovered Claude dirs across reconnects.
// It uses an independent mutex and never calls back into the node root package while holding mu.
type StateDirty struct {
	connEpoch atomic.Uint64

	mu      sync.Mutex
	nextVer uint64
	entries map[string]DirtyRecord
	dirs    []string
}

func NewStateDirty() *StateDirty { return &StateDirty{entries: map[string]DirtyRecord{}} }

func (s *StateDirty) NextConnEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.connEpoch.Add(1)
}

func (s *StateDirty) ConnEpoch() uint64 {
	if s == nil {
		return 0
	}
	if v := s.connEpoch.Load(); v > 0 {
		return v
	}
	return 1
}

// Record stores the newest state for session (evicting oldest past 2048) and returns its version.
func (s *StateDirty) Record(session string, payload []byte) uint64 {
	if s == nil || session == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]DirtyRecord{}
	}
	s.nextVer++
	if _, exists := s.entries[session]; !exists && len(s.entries) >= maxDirtyStates {
		var oldestKey string
		var oldestVer uint64
		for k, e := range s.entries {
			if oldestKey == "" || e.version < oldestVer {
				oldestKey, oldestVer = k, e.version
			}
		}
		delete(s.entries, oldestKey)
	}
	s.entries[session] = DirtyRecord{session: session, version: s.nextVer, payload: bytes.Clone(payload)}
	return s.nextVer
}

func (s *StateDirty) ClearClean(session string, expectedVer uint64) {
	if s == nil || session == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.entries[session]; ok && (expectedVer == 0 || cur.version <= expectedVer) {
		delete(s.entries, session)
	}
}

func (s *StateDirty) MatchesVersion(session string, version uint64) bool {
	if s == nil || session == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.entries[session]
	return ok && cur.version == version
}

func (s *StateDirty) SnapshotDirty() []DirtyRecord {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	out := make([]DirtyRecord, 0, len(s.entries))
	for _, rec := range s.entries {
		out = append(out, DirtyRecord{session: rec.session, version: rec.version, payload: bytes.Clone(rec.payload)})
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b DirtyRecord) int { return cmp.Compare(a.version, b.version) })
	return out
}

func (s *StateDirty) RecordFoundClaudeDirs(dirs []string) {
	if s == nil || len(dirs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range dirs {
		if d == "" || slices.Contains(s.dirs, d) {
			continue
		}
		if len(s.dirs) >= maxFoundDirs {
			copy(s.dirs, s.dirs[1:])
			s.dirs[len(s.dirs)-1] = d
			continue
		}
		s.dirs = append(s.dirs, d)
	}
}

func (s *StateDirty) MissingClaudeDirs(known []string) []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var missing []string
	for _, d := range s.dirs {
		if !slices.Contains(known, d) {
			missing = append(missing, d)
		}
	}
	return missing
}

// transientNodeStateKeys are node-local session record fields not stored in db.NodeSession.
var transientNodeStateKeys = map[string]bool{
	"is_leader": true, "main_compact_window": true,
	"style_instructions": true, "supervision_instructions": true, "supervision_role": true,
	"task_instructions": true, "task_instruction_file": true, "task_instruction_channel": true,
	"task_id": true, "workspace_id": true, "workspace_host": true, "workspace_label": true,
	"persona_tab": true, "auto_degraded": true,
	"compaction": true, "round_fork_of": true, "start_title": true,
	"model_from_recovery": true,
	"codex_start_tier":    true, "guest_web_read": true,
}

// StateMatchesRemote compares local vs remote session record JSON, ignoring transient fields and UTC/microsecond timestamp formatting.
func StateMatchesRemote(localJSON, remoteJSON []byte) bool {
	if bytes.Equal(localJSON, remoteJSON) {
		return true
	}
	var loc, rem map[string]any
	if json.Unmarshal(localJSON, &loc) != nil || json.Unmarshal(remoteJSON, &rem) != nil {
		return false
	}
	norm := func(m map[string]any) (time.Time, bool) {
		var started time.Time
		var has bool
		if raw, ok := m["started_at"].(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, raw); err == nil && !t.IsZero() {
				started, has = t.UTC().Truncate(time.Microsecond), true
			}
		}
		delete(m, "started_at")
		for k, v := range m {
			if transientNodeStateKeys[k] || v == nil {
				delete(m, k)
			}
		}
		return started, has
	}
	locT, locHas := norm(loc)
	remT, remHas := norm(rem)
	if locHas && (!remHas || !locT.Equal(remT)) {
		return false
	}
	return reflect.DeepEqual(loc, rem)
}

const remoteSessionFilterWindow = 59 * 24 * time.Hour

// isAgedOutRemoteFilter reports whether payload matches a session intentionally omitted by
// db.NodeSessions's 60-day query filter (older than 59d, no creation_id, non-user/exit stop_cause).
func isAgedOutRemoteFilter(payload []byte, now time.Time) bool {
	var hdr struct {
		StartedAt  time.Time `json:"started_at"`
		CreationID string    `json:"creation_id"`
		StopCause  string    `json:"stop_cause"`
	}
	if json.Unmarshal(payload, &hdr) != nil || hdr.StartedAt.IsZero() || hdr.CreationID != "" {
		return false
	}
	if hdr.StopCause == "user" || hdr.StopCause == "exit" {
		return false
	}
	return now.Sub(hdr.StartedAt) > remoteSessionFilterWindow
}

// ReconcileRemote returns the dirty writes that still need to be sent after comparing their persisted bytes with the
// manager's copy. The returned payloads are independent copies.
func (s *StateDirty) ReconcileRemote(remote map[string][]byte) []recordwire.PendingWrite {
	if s == nil {
		return nil
	}
	now := time.Now()
	var resend []recordwire.PendingWrite
	for _, rec := range s.SnapshotDirty() {
		if rem, ok := remote[rec.session]; ok {
			if StateMatchesRemote(rec.payload, rem) {
				s.ClearClean(rec.session, rec.version)
				continue
			}
		} else if isAgedOutRemoteFilter(rec.payload, now) {
			s.mu.Lock()
			cur, ok := s.entries[rec.session]
			skip := false
			if ok && cur.version == rec.version {
				if cur.resyncs >= 1 {
					delete(s.entries, rec.session)
					skip = true
				} else {
					cur.resyncs++
					s.entries[rec.session] = cur
				}
			}
			s.mu.Unlock()
			if skip {
				continue
			}
		}
		resend = append(resend, recordwire.PendingWrite{
			Session: rec.session,
			Version: rec.version,
			Payload: bytes.Clone(rec.payload),
		})
	}
	return resend
}

// RecordState records the JSON encoding of a state snapshot and returns its version.
func RecordState[T any](s *StateDirty, session string, v T) uint64 {
	if s == nil || session == "" {
		return 0
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return s.Record(session, raw)
}
