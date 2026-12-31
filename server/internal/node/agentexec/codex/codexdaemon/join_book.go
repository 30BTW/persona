package codexdaemon

import (
	"sync"
	"time"
)

type joinEntry struct {
	busy     bool
	fails    int
	failedAt time.Time
	nextAt   time.Time
	note     string
}

// JoinBook tracks per-session background app-server join attempts, retry
// backoff, and diagnostic notes. Zero value is ready to use.
type JoinBook struct {
	mu      sync.Mutex
	entries map[string]joinEntry
}

// Due reports whether id is eligible for a background join attempt at now.
func (b *JoinBook) Due(id string, now time.Time, retry time.Duration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.entries[id]
	return JoinDue(s.busy, s.nextAt, s.failedAt, now, retry)
}

// Start marks id busy for a join attempt when due.
func (b *JoinBook) Start(id string, now time.Time, retry time.Duration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[string]joinEntry{}
	}
	s := b.entries[id]
	if !JoinDue(s.busy, s.nextAt, s.failedAt, now, retry) {
		return false
	}
	s.busy = true
	b.entries[id] = s
	return true
}

// End records the result of a join attempt and schedules capped exponential backoff on error.
func (b *JoinBook) End(id string, err error, now time.Time, retry, maxRetry time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[string]joinEntry{}
	}
	if err == nil {
		b.entries[id] = joinEntry{}
		return
	}
	fails := b.entries[id].fails + 1
	wait := Backoff(fails, retry, maxRetry, DefaultJitter)
	b.entries[id] = joinEntry{
		fails:    fails,
		failedAt: now,
		nextAt:   now.Add(wait),
		note:     "接入 app-server 失败：" + err.Error(),
	}
}

// Note returns the last join failure note for id, or "".
func (b *JoinBook) Note(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.entries[id].note
}

// State returns id's failure count, busy flag, and next retry time.
func (b *JoinBook) State(id string) (fails int, busy bool, nextAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.entries[id]
	return s.fails, s.busy, s.nextAt
}
