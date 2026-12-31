package sessioncache

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/wireids"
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
	// withheld are the sessions of each machine that nobody is given a row of (Withhold).
	withheld map[string]map[string]bool
}

// Withhold has ids be all of mid's sessions that nobody is given a row of: what is kept of one goes, and nothing more is kept.
func (r *RecentStarts) Withhold(mid string, ids []wireids.SessionID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.withheld, mid)
	if len(ids) == 0 {
		return
	}
	if r.withheld == nil {
		r.withheld = map[string]map[string]bool{}
	}
	r.withheld[mid] = make(map[string]bool, len(ids))
	for _, id := range ids {
		r.withheld[mid][id.String()] = true
		delete(r.by, NewKey(mid, id.String()))
	}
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
	if r.withheld[mid][row.SessionID] {
		return
	}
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
		if first || e.expiresAt.Before(oldest) || (e.expiresAt.Equal(oldest) && keyLess(k, oldestKey)) {
			oldestKey, oldest, first = k, e.expiresAt, false
		}
	}
	if !first {
		delete(r.by, oldestKey)
	}
}

// InfoHiddenByDeletion reports whether a session's /info endpoint must return 404 because
// the session is hidden by the hub's deletion ledger (either its listed row is hidden by
// deletion, or it is unlisted and recorded in deleted without being an assistant conversation).
func InfoHiddenByDeletion(sid string, listed proto.Session, hasListed bool, deleted map[string]time.Time) bool {
	if len(deleted) == 0 || sid == "" {
		return false
	}
	if hasListed {
		return proto.SessionHiddenByDeletion(listed, deleted)
	}
	_, tombstoned := deleted[sid]
	return tombstoned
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

// ParseConversationStartReply extracts the started session from a 200 POST /api/v1/assistant/conversations reply.
func ParseConversationStartReply(method, path string, status int, body []byte) (proto.Session, bool) {
	if method != "POST" || path != "/api/v1/assistant/conversations" || status != 200 {
		return proto.Session{}, false
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if json.Unmarshal(body, &started) != nil || started.Session.SessionID == "" || started.Session.MachineID == "" {
		return proto.Session{}, false
	}
	return started.Session, true
}

// RecordIfUnlisted retains row for exact-lookup fallback when machine ownership, deletion, and listing checks allow.
func (r *RecentStarts) RecordIfUnlisted(mid, owner, manager string, row proto.Session, now time.Time, hidden, listed bool) {
	if mid == "" || row.SessionID == "" || row.IsDeleted() || (manager != "" && owner != manager) || hidden || listed {
		return
	}
	row.MachineID = mid
	row.Manager = owner
	r.Record(mid, row, now)
}

// ResolveExact resolves an exact machine_id + session_id lookup from recent starts, enforcing manager, deletion,
// listing, archive, told-filtering, and MatchesExact visibility rules.
func (r *RecentStarts) ResolveExact(
	opts sessionlist.Options,
	mid, owner, sid string,
	now time.Time,
	isDeleted func(proto.Session) bool,
	isListed func() bool,
	filterRow func(proto.Session) proto.Session,
) (any, bool) {
	if opts.Machine == "" || sid == "" || mid == "" || (opts.Manager != "" && owner != opts.Manager) {
		return nil, false
	}
	row, ok := r.Lookup(mid, sid, now)
	if !ok {
		return nil, false
	}
	if row.IsDeleted() || (isDeleted != nil && isDeleted(row)) || (isListed != nil && isListed()) {
		r.Forget(mid, sid)
		return nil, false
	}
	if row.Archived && !row.Assistant {
		return nil, false
	}
	if filterRow != nil {
		row = filterRow(row)
	}
	return resolveExactRow(opts, mid, owner, row, false)
}
