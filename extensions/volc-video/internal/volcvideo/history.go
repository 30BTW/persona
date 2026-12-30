package volcvideo

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
	"github.com/nwverse/persona-extensions/pluginkit"
)

// historyFile is where the recent tasks are kept in the extension's data directory.
const historyFile = "history.json"

// historyMost is how many tasks the page keeps; older ones are dropped.
const historyMost = 50

// historyFileMaxBytes caps how much history.json data is read from disk.
const historyFileMaxBytes = 2 << 20

// Record is one task the extension made, as the page shows it. The API key is never part of it; a video link is, so
// the owner can open the result while the link lasts.
type Record struct {
	ID                 string    `json:"id"`
	Model              string    `json:"model"`
	Prompt             string    `json:"prompt"`
	Resolution         string    `json:"resolution,omitempty"`
	Ratio              string    `json:"ratio,omitempty"`
	Duration           int       `json:"duration,omitempty"`
	Seed               *int64    `json:"seed,omitempty"`
	GenerateAudio      *bool     `json:"generate_audio,omitempty"`
	State              ark.State `json:"state"`
	VideoURL           string    `json:"video_url,omitempty"`
	Error              string    `json:"error,omitempty"`
	RequestID          string    `json:"request_id,omitempty"`
	RequestFingerprint string    `json:"request_fingerprint,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// history is the recent tasks, newest first, kept on disk.
type history struct {
	mu      sync.Mutex
	path    string
	records []Record
}

func validRecordState(s ark.State) bool {
	switch s {
	case ark.StateQueued, ark.StateRunning, ark.StateSucceeded, ark.StateFailed:
		return true
	}
	return false
}

func cloneRecord(r Record) Record {
	if r.Seed != nil {
		v := *r.Seed
		r.Seed = &v
	}
	if r.GenerateAudio != nil {
		v := *r.GenerateAudio
		r.GenerateAudio = &v
	}
	return r
}

// load reads the tasks kept in dir (none when the file is absent, oversized, symlinked, or unreadable: a broken file
// costs the page's history, not the extension).
func (h *history) load(dir string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = nil
	h.path = ""
	if dir == "" {
		return
	}
	h.path = filepath.Join(dir, historyFile)
	info, err := os.Lstat(h.path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > historyFileMaxBytes {
		return
	}
	f, err := os.Open(h.path)
	if err != nil {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(f, historyFileMaxBytes+1))
	_ = f.Close()
	if err != nil || len(raw) > historyFileMaxBytes {
		return
	}
	var kept []Record
	if json.Unmarshal(raw, &kept) != nil {
		return
	}
	seen := make(map[string]struct{}, len(kept))
	for i := range kept {
		r := kept[i]
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" || !validRecordState(r.State) {
			continue
		}
		if _, dup := seen[r.ID]; dup {
			continue
		}
		if r.State == ark.StateSucceeded {
			if !httpsLink(r.VideoURL) {
				continue
			}
		} else if r.VideoURL != "" && !httpsLink(r.VideoURL) {
			r.VideoURL = ""
		}
		seen[r.ID] = struct{}{}
		h.records = append(h.records, cloneRecord(r))
		if len(h.records) == historyMost {
			break
		}
	}
}

// add puts r first (a task with the same id replaces the one there).
func (h *history) add(r Record) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.put(cloneRecord(r))
	h.save()
}

// update changes the task id, if it is kept, and saves. It reports whether the task was there.
func (h *history) update(id string, f func(*Record)) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.records {
		if h.records[i].ID == id {
			f(&h.records[i])
			h.records[i].UpdatedAt = time.Now().UTC()
			h.save()
			return true
		}
	}
	return false
}

// list is a copy of the tasks, newest first.
func (h *history) list() []Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Record, len(h.records))
	for i, r := range h.records {
		out[i] = cloneRecord(r)
	}
	return out
}

// find returns a copy of the task record with id, if kept.
func (h *history) find(id string) (Record, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.records {
		if r.ID == id {
			return cloneRecord(r), true
		}
	}
	return Record{}, false
}

// unfinished are the tasks that may still change, newest first, at most n.
func (h *history) unfinished(n int) []Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Record
	for _, r := range h.records {
		if r.State.Terminal() {
			continue
		}
		out = append(out, cloneRecord(r))
		if len(out) == n {
			break
		}
	}
	return out
}

func (h *history) put(r Record) {
	for i := range h.records {
		if h.records[i].ID == r.ID {
			h.records = append(h.records[:i], h.records[i+1:]...)
			break
		}
	}
	h.records = append([]Record{r}, h.records...)
	if len(h.records) > historyMost {
		h.records = h.records[:historyMost]
	}
}

// save writes the tasks atomically; a failure leaves the page's history in memory for this run.
func (h *history) save() {
	if h.path == "" {
		return
	}
	raw, err := json.Marshal(h.records)
	if err != nil {
		return
	}
	if err := pluginkit.WriteFileAtomic(h.path, raw, 0o600); err != nil {
		return
	}
}
