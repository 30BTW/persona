package idleclose

import (
	"context"
	"errors"
	"slices"
	"sync"
)

// ErrCloseFenceActive reports that a guarded idle close already holds the shared fence for a session. Callers wait for
// the returned channel to close and retry, matching the root's outside-direction and to-do write paths.
var ErrCloseFenceActive = errors.New("guarded idle close in flight")

// SessionKey is a canonical (machine id, session id) pair that names one guarded close fence.
type SessionKey = [2]string

// CloseFenceBook is the concurrency-safe registry of irreversible guarded-close fences keyed by
// (canonicalMachine, sessionID). Its lock is always a leaf lock: callers may hold the to-do write lock or the
// directions lock when querying it, and never acquire another lock while holding this one.
type CloseFenceBook struct {
	mu      sync.Mutex
	closing map[SessionKey][]chan struct{}
}

// For returns the close channel for the first matching fenced session, or nil when none is active. A non-empty machine
// matches an exact canonical key; an empty machine scans every machine for the session id (the root's cross-machine
// fallback). Empty session ids are skipped.
func (b *CloseFenceBook) For(machine string, sessionIDs ...string) chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.closing) == 0 {
		return nil
	}
	for _, sid := range sessionIDs {
		if sid == "" {
			continue
		}
		if machine != "" {
			if chs := b.closing[SessionKey{machine, sid}]; len(chs) > 0 {
				return chs[len(chs)-1]
			}
			continue
		}
		for k, chs := range b.closing {
			if k[1] == sid && len(chs) > 0 {
				return chs[len(chs)-1]
			}
		}
	}
	return nil
}

// ForSessions returns the close channel for any of the given canonical (machine, session) pairs. A pair with an empty
// machine matches by session id across all machines.
func (b *CloseFenceBook) ForSessions(sessions []SessionKey) chan struct{} {
	if len(sessions) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.closing) == 0 {
		return nil
	}
	for _, ref := range sessions {
		if ref[1] == "" {
			continue
		}
		if ref[0] != "" {
			if chs := b.closing[ref]; len(chs) > 0 {
				return chs[len(chs)-1]
			}
			continue
		}
		for k, chs := range b.closing {
			if k[1] == ref[1] && len(chs) > 0 {
				return chs[len(chs)-1]
			}
		}
	}
	return nil
}

// Active reports whether any fence is held for machine/sid.
func (b *CloseFenceBook) Active(machine, sid string) bool {
	return b.For(machine, sid) != nil
}

// Wait blocks until no fence matches machine/sessionIDs or ctx is done. It re-queries after every released fence so a
// second concurrent close is waited out too.
func (b *CloseFenceBook) Wait(ctx context.Context, machine string, sessionIDs ...string) error {
	for {
		ch := b.For(machine, sessionIDs...)
		if ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Acquire installs one shared close channel for every unique non-empty key and returns the once-only release. Multiple
// overlapping acquisitions on the same key stay tracked independently so releasing a newer fence never clears an older
// guarded close that is still in flight.
func (b *CloseFenceBook) Acquire(keys []SessionKey) func() {
	done := make(chan struct{})
	unique := make([]SessionKey, 0, len(keys))
	seen := make(map[SessionKey]bool, len(keys))
	for _, k := range keys {
		if k[1] == "" || seen[k] {
			continue
		}
		seen[k] = true
		unique = append(unique, k)
	}
	b.mu.Lock()
	if b.closing == nil {
		b.closing = map[SessionKey][]chan struct{}{}
	}
	for _, k := range unique {
		b.closing[k] = append(b.closing[k], done)
	}
	b.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			for _, k := range unique {
				chs := b.closing[k]
				if idx := slices.Index(chs, done); idx >= 0 {
					chs = slices.Delete(chs, idx, idx+1)
					if len(chs) == 0 {
						delete(b.closing, k)
					} else {
						b.closing[k] = chs
					}
				}
			}
			b.mu.Unlock()
			close(done)
		})
	}
}
