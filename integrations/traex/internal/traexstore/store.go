// Package traexstore discovers TRAE CLI sessions on disk and projects their
// rollout/history files into runtime.sock session rows and transcript items.
//
// It is strictly read-only: it never creates, locks or mutates the CLI home.
// The rollout Reader's byte-offset cursors make tailing a file the CLI is
// still appending to safe: a half-written trailing line stays parked and is
// delivered only once its newline arrives.
package traexstore

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	codexhistory "github.com/nwverse/persona/integrations/codex-sdk-go/history"
	codexpaths "github.com/nwverse/persona/integrations/codex-sdk-go/paths"
	"github.com/nwverse/persona/integrations/codex-sdk-go/rollout"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/traexhome"
)

// MaxItems bounds a single full read so a huge transcript cannot flood one
// frame; callers page with AfterSeq/Limit.
const MaxItems = 2000

// Session is one discovered TRAE conversation.
type Session struct {
	ID        string
	Title     string
	CWD       string
	Model     string
	Path      string
	UpdatedAt time.Time
	StartedAt time.Time
	LastText  string
	Size      int64
	// ActiveWriter is true when a live thread-writer lock names this thread.
	ActiveWriter bool
}

// ReadOptions controls a transcript read.
type ReadOptions struct {
	// AfterSeq returns only items with seq > AfterSeq.
	AfterSeq int64
	// Limit caps the returned items (0 defaults to 500, capped at MaxItems).
	Limit int
}

// Store reads one TRAE home. It is safe for concurrent use; every scan opens
// and closes files independently.
type Store struct {
	home string
}

// New opens a store rooted at home.
func New(home string) *Store { return &Store{home: home} }

// Home returns the configured home.
func (s *Store) Home() string { return s.home }

// Scan discovers every rollout-backed conversation and enriches it from the
// history index and writer locks. Rows are sorted by session id for stable
// output.
func (s *Store) Scan() ([]Session, error) {
	files, err := codexpaths.FindRollouts(s.home)
	if err != nil {
		return nil, err
	}

	// history.jsonl: first prompt and latest prompt per session.
	prompts := s.promptIndex()
	// session_index.jsonl: canonical thread names and updated times.
	names := s.threadIndex()
	owners := traexhome.WriterOwners(s.home)

	byID := map[string]*Session{}
	for _, f := range files {
		id := codexpaths.RolloutID(f)
		if id == "" {
			continue
		}
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		// Fork files share the root thread id; keep the newest rollout as the
		// canonical transcript for this conversation.
		if cur, ok := byID[id]; ok && cur.Size >= st.Size() && !st.ModTime().After(cur.UpdatedAt) {
			continue
		}
		sess := &Session{
			ID:        id,
			Path:      f,
			Size:      st.Size(),
			UpdatedAt: st.ModTime().UTC(),
		}
		if meta, err := firstMeta(f); err == nil && meta != nil {
			if meta.Cwd != "" {
				sess.CWD = meta.Cwd
			}
			if !meta.Timestamp.IsZero() {
				sess.StartedAt = meta.Timestamp.UTC()
			}
		}
		if name, ok := names[id]; ok && name.ThreadName != "" {
			sess.Title = name.ThreadName
			if !name.UpdatedAt.IsZero() && name.UpdatedAt.After(sess.UpdatedAt) {
				sess.UpdatedAt = name.UpdatedAt.UTC()
			}
		}
		// The rollout's final assistant text is the preferred preview.
		if text, err := lastAssistantText(f); err == nil && strings.TrimSpace(text) != "" {
			sess.LastText = clip(text, 400)
		}
		if p, ok := prompts[id]; ok {
			if sess.Title == "" && p.First != "" {
				sess.Title = clip(p.First, 120)
			}
			if sess.LastText == "" && p.Last != "" {
				sess.LastText = clip(p.Last, 400)
			}
			if p.LastTS.After(sess.UpdatedAt) {
				sess.UpdatedAt = p.LastTS
			}
		}
		if owner, ok := owners[id]; ok && owner.Alive() {
			sess.ActiveWriter = true
		}
		byID[id] = sess
	}

	out := make([]Session, 0, len(byID))
	for _, sess := range byID {
		if sess.Title == "" {
			sess.Title = "TRAE session " + shortID(sess.ID)
		}
		out = append(out, *sess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Rows projects discovered sessions onto runtime.sock SessionRows.
func (s *Store) Rows() ([]runtimesdk.SessionRow, error) {
	sessions, err := s.Scan()
	if err != nil {
		return nil, err
	}
	rows := make([]runtimesdk.SessionRow, 0, len(sessions))
	for _, sess := range sessions {
		status := "offline"
		if sess.ActiveWriter {
			status = "working"
		}
		rows = append(rows, runtimesdk.SessionRow{
			SessionID:        sess.ID,
			Title:            sess.Title,
			CWD:              sess.CWD,
			Status:           status,
			Agent:            "traex",
			AgentLabel:       "TRAE CLI",
			Model:            sess.Model,
			UpdatedAt:        formatTime(sess.UpdatedAt),
			StartedAt:        formatTime(sess.StartedAt),
			LastText:         sess.LastText,
			Rev:              sess.Size,
			Launcher:         "traex",
			Starting:         false,
			StartedByPersona: true,
		})
	}
	return rows, nil
}

// ReadItems reads the transcript items for one session id. It resolves the
// rollout path through the scan so callers only need the canonical thread id.
func (s *Store) ReadItems(sessionID string, opts ReadOptions) ([]runtimesdk.SessionItem, int64, error) {
	path, err := s.PathFor(sessionID)
	if err != nil {
		return nil, 0, err
	}
	events, err := rollout.ReadAll(path)
	if err != nil {
		return nil, 0, err
	}
	items := eventsToItems(events)
	toSeq := int64(len(items))
	filtered := make([]runtimesdk.SessionItem, 0, len(items))
	for _, it := range items {
		if it.Seq <= opts.AfterSeq {
			continue
		}
		filtered = append(filtered, it)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 500
	}
	if limit > MaxItems {
		limit = MaxItems
	}
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, toSeq, nil
}

// Tail reads events appended after byte offset and returns their items plus
// the new cursor. A half-written trailing line leaves offset unchanged and is
// reported via Partial=true (the parked fragment is exposed by the reader),
// so the caller can retry after the writer flushes. seqStart is the sequence
// number assigned to the first returned item.
func (s *Store) Tail(sessionID string, offset, seqStart int64) (items []runtimesdk.SessionItem, nextOffset int64, partial bool, err error) {
	path, err := s.PathFor(sessionID)
	if err != nil {
		return nil, offset, false, err
	}
	r, err := rollout.NewReaderAt(path, offset)
	if err != nil {
		return nil, offset, false, err
	}
	defer r.Close()

	seq := seqStart
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if r.PartialLine() != nil {
				return items, r.Offset(), true, nil
			}
			if errors.Is(err, rollout.ErrMalformedLine) {
				// The complete malformed line was consumed; keep scanning.
				continue
			}
			return items, r.Offset(), false, err
		}
		mapped := eventToItems(ev, seq)
		items = append(items, mapped...)
		seq += int64(len(mapped))
	}
	return items, r.Offset(), false, nil
}

// CurrentCursor returns the committed byte offset (after the last complete
// newline-terminated line) and the number of projected items for a session.
// It is the safe starting point for tailing a file that may already be large:
// a trailing half-written line is excluded.
func (s *Store) CurrentCursor(sessionID string) (offset int64, seq int64, err error) {
	path, err := s.PathFor(sessionID)
	if err != nil {
		return 0, 0, err
	}
	r, err := rollout.NewReader(path)
	if err != nil {
		return 0, 0, err
	}
	defer r.Close()
	count := int64(0)
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if r.PartialLine() != nil {
				break
			}
			if errors.Is(err, rollout.ErrMalformedLine) {
				continue
			}
			return 0, 0, err
		}
		count += int64(len(eventToItems(ev, count+1)))
	}
	return r.Offset(), count, nil
}

// PathFor resolves a session id to its canonical rollout path.
func (s *Store) PathFor(sessionID string) (string, error) {
	if !codexpaths.IsUUID(sessionID) {
		return "", fmt.Errorf("traexstore: invalid session id %q", sessionID)
	}
	files, err := codexpaths.FindRollouts(s.home)
	if err != nil {
		return "", err
	}
	var match string
	var matchSize int64
	for _, f := range files {
		if codexpaths.RolloutID(f) != sessionID {
			continue
		}
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		if st.Size() > matchSize {
			match, matchSize = f, st.Size()
		}
	}
	if match == "" {
		return "", ErrSessionNotFound
	}
	return match, nil
}

// ErrSessionNotFound is returned when no rollout backs the requested id.
var ErrSessionNotFound = errors.New("traexstore: session not found")

type promptIndex struct {
	First  string
	Last   string
	LastTS time.Time
}

func (s *Store) promptIndex() map[string]promptIndex {
	path := codexpaths.HistoryFile(s.home)
	entries, err := codexhistory.ReadEntries(path)
	if err != nil {
		return map[string]promptIndex{}
	}
	out := map[string]promptIndex{}
	for _, e := range entries {
		if e.SessionID == "" {
			continue
		}
		p := out[e.SessionID]
		if p.First == "" {
			p.First = e.Text
		}
		p.Last = e.Text
		if !e.Time.IsZero() {
			p.LastTS = e.Time
		} else if e.TS > 0 {
			p.LastTS = time.Unix(e.TS, 0).UTC()
		}
		out[e.SessionID] = p
	}
	return out
}

func (s *Store) threadIndex() map[string]codexhistory.ThreadIndex {
	rows, err := codexhistory.ReadThreadIndex(codexpaths.SessionIndexFile(s.home))
	if err != nil {
		return map[string]codexhistory.ThreadIndex{}
	}
	out := make(map[string]codexhistory.ThreadIndex, len(rows))
	for _, r := range rows {
		if r.ID != "" {
			out[r.ID] = r
		}
	}
	return out
}

func firstMeta(path string) (*rollout.SessionMeta, error) {
	events, err := rollout.ReadAll(path)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		if ev.Session != nil {
			return ev.Session, nil
		}
	}
	return nil, nil
}

func lastAssistantText(path string) (string, error) {
	events, err := rollout.ReadAll(path)
	if err != nil {
		return "", err
	}
	var last string
	for _, ev := range events {
		if ev.Item != nil && (ev.Item.Role == "assistant" || ev.PayloadType == rollout.PayloadAgentMessage) {
			if t := ev.Item.TextContent(); strings.TrimSpace(t) != "" {
				last = t
			}
		}
		if ev.Message != nil && ev.Message.Type == rollout.PayloadAgentMessage && ev.Message.Message != "" {
			last = ev.Message.Message
		}
	}
	return last, nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func shortID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	return id
}

// RelPath returns the home-relative slash path for a rollout, for wire use.
func RelPath(home, path string) string {
	rel, err := filepath.Rel(home, path)
	if err != nil {
		return codexpaths.ToSlash(path)
	}
	return codexpaths.ToSlash(rel)
}
