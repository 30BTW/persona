package codexqueue

import (
	"sync"
	"time"
)

type cacheEntry struct {
	at       time.Time
	texts    []string
	revision string
}

type refreshState[R any] struct {
	repoll bool
	remote R
	done   chan struct{}
}

// WireCache keeps the latest `thread/queue/list` texts per Codex session for its projection, coalescing per-session
// async refreshes and fencing stale responses against newer local writes. Its keys are public session ids, which say the
// Codex home too: threads of two homes can have the same id.
type WireCache[R any] struct {
	initOnce   sync.Once
	mu         sync.Mutex
	m          map[string]cacheEntry
	gens       map[string]uint64
	refreshing map[string]*refreshState[R]
}

func (q *WireCache[R]) init() {
	q.initOnce.Do(func() {
		q.m = map[string]cacheEntry{}
		q.gens = map[string]uint64{}
		q.refreshing = map[string]*refreshState[R]{}
	})
}

// Remember replaces the projected queue texts for a session at now.
func (q *WireCache[R]) Remember(sessionID string, texts []string, now time.Time) {
	q.RememberRevision(sessionID, texts, "", now)
}

// RememberRevision stores the identity and texts of the same wire read.
func (q *WireCache[R]) RememberRevision(sessionID string, texts []string, revision string, now time.Time) {
	if sessionID == "" {
		return
	}
	cp := append([]string(nil), texts...)
	q.init()
	q.mu.Lock()
	q.m[sessionID] = cacheEntry{at: now, texts: cp, revision: revision}
	q.gens[sessionID]++
	q.mu.Unlock()
}

func withinWindow(at, now time.Time, ttl time.Duration) bool {
	elapsed := now.Sub(at)
	return elapsed >= 0 && elapsed <= ttl
}

// Append adds one text to a session's fresh projection, dropping expired rows first.
func (q *WireCache[R]) Append(sessionID, text string, now time.Time, ttl time.Duration) {
	if sessionID == "" || text == "" {
		return
	}
	q.init()
	q.mu.Lock()
	e := q.m[sessionID]
	if e.at.IsZero() || !withinWindow(e.at, now, ttl) {
		e.texts = nil
	}
	e.revision = "" // Optimistic text has no authoritative submission identity.
	e.at = now
	e.texts = append(append([]string(nil), e.texts...), text)
	q.m[sessionID] = e
	q.gens[sessionID]++
	q.mu.Unlock()
}

// Cached returns the fresh projected queue texts for sessionID and whether a fresh entry exists.
func (q *WireCache[R]) Cached(sessionID string, now time.Time, ttl time.Duration) ([]string, bool) {
	texts, _, ok := q.CachedRevision(sessionID, now, ttl)
	return texts, ok
}

// CachedRevision reads both parts under the same lock.
func (q *WireCache[R]) CachedRevision(sessionID string, now time.Time, ttl time.Duration) ([]string, string, bool) {
	if sessionID == "" {
		return nil, "", false
	}
	q.init()
	q.mu.Lock()
	e, ok := q.m[sessionID]
	q.mu.Unlock()
	if !ok || !withinWindow(e.at, now, ttl) {
		return nil, "", false
	}
	return append([]string(nil), e.texts...), e.revision, true
}

// ActiveRefreshDone returns the completion channel for an in-flight refresh of sessionID, if any.
func (q *WireCache[R]) ActiveRefreshDone(sessionID string) <-chan struct{} {
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if st := q.refreshing[sessionID]; st != nil {
		return st.done
	}
	return nil
}

// Refresh schedules or coalesces an async wire refresh for sessionID.
func (q *WireCache[R]) Refresh(
	sessionID string,
	remote R,
	list func(R, string) ([]string, []string, error),
	onCommitted func(R, []string),
) {
	if list == nil {
		return
	}
	q.RefreshRevision(sessionID, remote, func(r R, id string) ([]string, []string, string, error) {
		texts, ids, err := list(r, id)
		return texts, ids, "", err
	}, onCommitted)
}

// RefreshRevision fences the revision with the same generation as the queue.
func (q *WireCache[R]) RefreshRevision(sessionID string, remote R, list func(R, string) ([]string, []string, string, error), onCommitted func(R, []string)) {
	if sessionID == "" || list == nil {
		return
	}
	q.init()
	q.mu.Lock()
	if st, active := q.refreshing[sessionID]; active {
		st.repoll = true
		st.remote = remote
		q.mu.Unlock()
		return
	}
	st := &refreshState[R]{remote: remote, done: make(chan struct{})}
	q.refreshing[sessionID] = st
	startGen := q.gens[sessionID]
	q.mu.Unlock()

	go func(cur R, gen uint64) {
		defer func() {
			if recover() != nil {
				q.mu.Lock()
				if q.refreshing[sessionID] == st {
					delete(q.refreshing, sessionID)
				}
				q.mu.Unlock()
			}
			close(st.done)
		}()
		for {
			texts, clientIDs, revision, err := list(cur, sessionID)
			q.mu.Lock()
			stale := q.gens[sessionID] != gen || st.repoll
			if err == nil && !stale {
				q.m[sessionID] = cacheEntry{at: time.Now(), revision: revision, texts: append([]string(nil), texts...)}
				q.gens[sessionID]++
				delete(q.refreshing, sessionID)
				q.mu.Unlock()
				if onCommitted != nil {
					onCommitted(cur, clientIDs)
				}
				return
			}
			if st.repoll {
				st.repoll = false
				cur = st.remote
				gen = q.gens[sessionID]
				q.mu.Unlock()
				continue
			}
			delete(q.refreshing, sessionID)
			q.mu.Unlock()
			return
		}
	}(remote, startGen)
}
