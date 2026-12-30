package codexask

import (
	"os"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ArchiveWatch keeps just the session IDs of native questions sent to the manager, until
// their deadlines. A resident node keeps the watch across connections, but each connection
// must confirm archives from its own inventory.
type ArchiveWatch struct {
	mu    sync.Mutex
	until map[string]time.Time
}

// Published remembers only cards that reached the wire. A missing card can still be
// pending on the manager, including when the rollout has aged out of the question scan.
func (w *ArchiveWatch) Published(cards []proto.Interaction) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ix := range cards {
		if !ix.IsNativeCodexQuestion() || ix.SessionID == "" || !ix.ExpiresAt.After(w.until[ix.SessionID]) {
			continue
		}
		if w.until == nil {
			w.until = make(map[string]time.Time)
		}
		w.until[ix.SessionID] = ix.ExpiresAt
	}
}

// ArchiveCheck combines the manager's pending sessions with questions this process published.
// Manager hints apply to this inventory only. They never prove an archive on their own.
type ArchiveCheck struct {
	sessions map[string]bool
	through  map[proto.CodexSessionID]time.Time
}

// Begin takes a private copy so a later manager snapshot can drop a restored candidate.
func (w *ArchiveWatch) Begin(now time.Time, pending *map[string]bool) ArchiveCheck {
	var check ArchiveCheck
	if pending != nil {
		check.sessions = make(map[string]bool, len(*pending))
		for id := range *pending {
			check.sessions[id] = false
		}
	}
	if w == nil {
		return check
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, until := range w.until {
		if !now.Before(until) {
			delete(w.until, id)
			continue
		}
		if check.sessions == nil {
			check.sessions = make(map[string]bool)
		}
		check.sessions[id] = false
	}
	return check
}

// Confirm records a native archive for this machine. Prefer the narrower bound when
// the database and the archived file both give evidence.
func (c *ArchiveCheck) Confirm(id string, through time.Time) {
	if _, watched := c.sessions[id]; !watched || through.IsZero() {
		return
	}
	c.sessions[id] = true
	sid := proto.CodexSessionID(id)
	if c.through[sid].IsZero() || through.Before(c.through[sid]) {
		if c.through == nil {
			c.through = make(map[proto.CodexSessionID]time.Time)
		}
		c.through[sid] = through.UTC()
	}
}

// Rollout bounds the withdrawal by the last write to the archived transcript. A rename
// preserves that time. A stale path or a failed stat is not evidence.
func (c *ArchiveCheck) Rollout(id, path string, stat func(string) (os.FileInfo, error)) {
	if _, watched := c.sessions[id]; !watched || path == "" {
		return
	}
	if info, err := stat(path); err == nil && info.Mode().IsRegular() {
		c.Confirm(id, info.ModTime())
	}
}

// Database intersects a fresh home-specific archive index with pending public IDs.
// A live pane may own a thread that an old snapshot still considers archived.
func (c *ArchiveCheck) Database(seen map[string]bool, archived map[string]time.Time) {
	for id := range c.sessions {
		if at, ok := archived[id]; ok && !seen[id] {
			c.Confirm(id, at)
		}
	}
}

// Watching allows the inventory to skip looking up evidence when no question is pending.
func (c ArchiveCheck) Watching() bool { return len(c.sessions) != 0 }

// Confirmed returns an immutable pair from one inventory generation.
func (check ArchiveCheck) Confirmed() ([]proto.CodexSessionID, map[proto.CodexSessionID]time.Time) {
	var ids []proto.CodexSessionID
	for id, archived := range check.sessions {
		if archived {
			ids = append(ids, proto.CodexSessionID(id))
		}
	}
	slices.Sort(ids)
	return ids, check.through
}
