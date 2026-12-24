package sessioncache

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

const (
	// RecentStartTTL bounds how long a newly started session remains eligible as an
	// exact-lookup fallback while waiting for its machine's full sessions.list.
	RecentStartTTL = 5 * time.Minute
	// recentStartCap bounds the number of fallback entries retained in memory per hub.
	recentStartCap = 256
)

type recentStartEntry struct {
	row       proto.Session
	expiresAt time.Time
}

// RecentStarts holds a short-lived, bounded map of sessions just returned by a start
// endpoint (POST /api/v1/sessions or POST /api/v1/assistant/conversations) so exact
// lookups on GET /api/v1/sessions can still find them while a slow node sessions.list
// catches up. Real rows from fleet.sessions always win and clear the fallback.
type RecentStarts struct {
	mu  sync.Mutex
	by  map[Key]recentStartEntry
	ttl time.Duration
}

// Record stores a newly started session for exact-lookup fallback until ttl elapses
// or the owning machine lists the session.
func (r *RecentStarts) Record(mid string, row proto.Session, now time.Time) {
	if r == nil || mid == "" || row.SessionID == "" || row.IsDeleted() {
		return
	}
	row.MachineID = mid
	r.mu.Lock()
	defer r.mu.Unlock()
	ttl := r.ttl
	if ttl <= 0 {
		ttl = RecentStartTTL
	}
	if r.by == nil {
		r.by = map[Key]recentStartEntry{}
	}
	r.pruneLocked(now)
	k := NewKey(mid, row.SessionID)
	if _, exists := r.by[k]; !exists && len(r.by) >= recentStartCap {
		r.evictOldestLocked()
	}
	r.by[k] = recentStartEntry{row: row, expiresAt: now.Add(ttl)}
}

// Lookup returns the remembered newly started session if it has not expired.
func (r *RecentStarts) Lookup(mid, sid string, now time.Time) (proto.Session, bool) {
	if r == nil || mid == "" || sid == "" {
		return proto.Session{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := NewKey(mid, sid)
	entry, ok := r.by[k]
	if !ok {
		return proto.Session{}, false
	}
	if !entry.expiresAt.After(now) {
		delete(r.by, k)
		return proto.Session{}, false
	}
	return entry.row, true
}

// Forget removes one session (for example when it is deleted or archived).
func (r *RecentStarts) Forget(mid, sid string) {
	if r == nil || mid == "" || sid == "" {
		return
	}
	r.mu.Lock()
	delete(r.by, NewKey(mid, sid))
	r.mu.Unlock()
}

// ReconcileListed clears fallback entries that are now present in the machine's
// authoritative session list (or archived list).
func (r *RecentStarts) ReconcileListed(mid string, list []proto.Session) {
	if r == nil || mid == "" || len(list) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.by) == 0 {
		return
	}
	for i := range list {
		delete(r.by, NewKey(mid, list[i].SessionID))
	}
}

func (r *RecentStarts) pruneLocked(now time.Time) {
	for k, e := range r.by {
		if !e.expiresAt.After(now) {
			delete(r.by, k)
		}
	}
}

func (r *RecentStarts) evictOldestLocked() {
	var oldestKey Key
	var oldest time.Time
	first := true
	for k, e := range r.by {
		if first || e.expiresAt.Before(oldest) {
			oldestKey, oldest, first = k, e.expiresAt, false
		}
	}
	if !first {
		delete(r.by, oldestKey)
	}
}

// ExactListItem builds a sessionlist.Item for a non-archived exact-lookup fallback row
// using the same wire encoding as active rows.
func ExactListItem(mid, owner string, row proto.Session) (sessionlist.Item, bool) {
	row.MachineID = mid
	row.Manager = owner
	raw, err := json.Marshal(&row)
	if err != nil {
		return sessionlist.Item{}, false
	}
	item := sessionlist.IndexedRow(mid, sessionlist.ListID(mid, row.SessionID), &row, true, owner, "", "", proto.SessionChildren{}, raw, sessionlist.Item{})
	return item, true
}
