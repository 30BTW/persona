package codexask

import (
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

// ArchiveCheck belongs to one inventory pass. Only that pass can confirm its candidates.
type ArchiveCheck struct{ sessions map[string]bool }

// Begin takes a private copy before the node reads the inventory outside the lock.
func (w *ArchiveWatch) Begin(now time.Time) ArchiveCheck {
	var check ArchiveCheck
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

// Confirm records an explicit native archive before the inventory drops its row.
func (c ArchiveCheck) Confirm(id string) {
	if _, watched := c.sessions[id]; watched {
		c.sessions[id] = true
	}
}

// Confirmed returns the session IDs in stable order for snapshot change detection.
func (check ArchiveCheck) Confirmed() []proto.CodexSessionID {
	var ids []proto.CodexSessionID
	for id, archived := range check.sessions {
		if archived {
			ids = append(ids, proto.CodexSessionID(id))
		}
	}
	slices.Sort(ids)
	return ids
}
