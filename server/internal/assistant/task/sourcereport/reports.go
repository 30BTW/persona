package sourcereport

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Tries is the shared maximum number of report attempts, used by both the row claim and the serialized step.
const Tries = 2

// Reports is the zero-value owner of source-report timers, wait floors and the run mutex.
type Reports struct {
	reportMu    sync.Mutex
	reporting   map[string]time.Time
	reportWaits map[string]time.Duration

	runMu sync.Mutex
}

// Schedule keeps the earliest timer for id. A later call that is not earlier is ignored; the timer callback rechecks
// the registered time under the lock and only then fires after releasing it.
func (r *Reports) Schedule(id string, wait time.Duration, clock func() time.Time, later func(time.Duration, func()), fire func(string)) {
	if clock == nil {
		clock = time.Now
	}
	when := clock().Add(wait)
	r.reportMu.Lock()
	if scheduled, ok := r.reporting[id]; ok && !when.Before(scheduled) {
		r.reportMu.Unlock()
		return
	}
	if r.reporting == nil {
		r.reporting = map[string]time.Time{}
	}
	r.reporting[id] = when
	r.reportMu.Unlock()
	later(wait, func() {
		r.reportMu.Lock()
		if !r.reporting[id].Equal(when) {
			r.reportMu.Unlock()
			return
		}
		delete(r.reporting, id)
		r.reportMu.Unlock()
		fire(id)
	})
}

// NoteWait remembers the longest answer wait observed for id.
func (r *Reports) NoteWait(id string, wait time.Duration) {
	r.reportMu.Lock()
	defer r.reportMu.Unlock()
	if wait <= r.reportWaits[id] {
		return
	}
	if r.reportWaits == nil {
		r.reportWaits = map[string]time.Duration{}
	}
	r.reportWaits[id] = wait
}

// WaitFloor returns at least wait and the longest remembered wait for id.
func (r *Reports) WaitFloor(id string, wait time.Duration) time.Duration {
	r.reportMu.Lock()
	defer r.reportMu.Unlock()
	return max(wait, r.reportWaits[id])
}

// ForgetWait drops the remembered floor for id.
func (r *Reports) ForgetWait(id string) {
	r.reportMu.Lock()
	defer r.reportMu.Unlock()
	delete(r.reportWaits, id)
}

// Run serializes the whole report step for id. The root supplies the reportable check, the preparation segment up to
// the claim, the row claim/send/release operations, the permanent-error classifier and the unreachable notification.
func (r *Reports) Run(
	id string,
	finalOnly bool,
	reportable func(string) bool,
	prepare func(context.Context, string, bool) (bool, func(error)),
	claim func(context.Context, string) (db.TodoSource, int, bool),
	send func(context.Context, db.TodoSource, string) error,
	release func(context.Context, string),
	permanent func(error) bool,
	logf func(string, ...any),
) {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if !reportable(id) {
		r.ForgetWait(id)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ready, notify := prepare(ctx, id, finalOnly)
	if !ready {
		return
	}
	src, attempts, ok := claim(ctx, id)
	if !ok {
		return
	}
	err := send(ctx, src, id)
	if err == nil {
		logf("todo %s: reported back to its source", id)
		return
	}
	logf("todo %s: report back (try %d): %v", id, attempts, err)
	if !permanent(err) && attempts < Tries {
		// A failure that may pass: the claim is given back and the next sweep tries again. The same key makes the second
		// try land once at Feishu even if the first had gone out.
		release(context.WithoutCancel(ctx), id)
		return
	}
	// It will not go (the chat refuses, the original is gone) or it has used its tries: the claim stays, so it is not
	// tried again, and the topic is told.
	notify(err)
}
