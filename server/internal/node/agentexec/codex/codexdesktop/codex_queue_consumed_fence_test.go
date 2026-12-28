package codexdesktop

import (
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type fenceEchoHost struct {
	queueFakeHost
	mu           sync.Mutex
	notified     []EchoRecord
	sessionPings int
}

func (h *fenceEchoHost) NotifyEcho(_, _ string, rec EchoRecord) {
	h.mu.Lock()
	h.notified = append(h.notified, rec)
	h.mu.Unlock()
}

func (h *fenceEchoHost) NotifySessionsSoon() {
	h.mu.Lock()
	h.sessionPings++
	h.mu.Unlock()
}

type fenceEchoLog struct {
	mu   sync.Mutex
	recs map[string]EchoRecord
}

func newFenceEchoLog() *fenceEchoLog {
	return &fenceEchoLog{recs: map[string]EchoRecord{}}
}

func (l *fenceEchoLog) put(sessionID, clientID string, rec EchoRecord) {
	l.mu.Lock()
	l.recs[sessionID+"/"+clientID] = rec
	l.mu.Unlock()
}

func (l *fenceEchoLog) Record(sessionID, clientID string) (EchoRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, ok := l.recs[sessionID+"/"+clientID]
	return r, ok
}

func (l *fenceEchoLog) Forget(sessionID, clientID string) {
	l.mu.Lock()
	delete(l.recs, sessionID+"/"+clientID)
	l.mu.Unlock()
}

func (l *fenceEchoLog) MarkQueuedStatus(sessionID, clientID string, consumed bool, now time.Time) (EchoRecord, bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := sessionID + "/" + clientID
	r, ok := l.recs[key]
	if !ok {
		return EchoRecord{}, false, false
	}
	if r.Line() != "" {
		return r, false, true
	}
	if consumed {
		if r.Withdrawn().IsZero() && !r.Consumed().IsZero() {
			return r, false, false
		}
		consumedAt := r.Consumed()
		if consumedAt.IsZero() {
			consumedAt = now
		}
		r = NewEchoRecord("", time.Time{}, consumedAt)
		l.recs[key] = r
		return r, true, false
	}
	if !r.Consumed().IsZero() || !r.Withdrawn().IsZero() {
		return r, false, false
	}
	r = NewEchoRecord("", now, time.Time{})
	l.recs[key] = r
	return r, true, false
}

func (l *fenceEchoLog) HasExpected(sessionID, clientID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, ok := l.recs[sessionID+"/"+clientID]
	return ok && r.Line() == "" && r.Withdrawn().IsZero() && r.Consumed().IsZero()
}

func (l *fenceEchoLog) WithdrawnQueuedMap(sessionID string, now time.Time, keep time.Duration) map[string]time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out map[string]time.Time
	prefix := sessionID + "/"
	for k, r := range l.recs {
		if len(k) <= len(prefix) || k[:len(prefix)] != prefix {
			continue
		}
		if r.Line() != "" || !r.Consumed().IsZero() || r.Withdrawn().IsZero() || (keep > 0 && now.Sub(r.Withdrawn()) > keep) {
			continue
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[k[len(prefix):]] = r.Withdrawn()
	}
	return out
}

type fenceWithdrawals struct {
	mu        sync.Mutex
	withdrawn map[string]time.Time
	consumed  map[string]time.Time
}

func newFenceWithdrawals() *fenceWithdrawals {
	return &fenceWithdrawals{
		withdrawn: map[string]time.Time{},
		consumed:  map[string]time.Time{},
	}
}

func (w *fenceWithdrawals) NoteQueued(string, string, string, string, int, time.Time) {}
func (w *fenceWithdrawals) DropTracking(string, string)                               {}
func (w *fenceWithdrawals) ObserveSnapshot(string, string, string, []string, int, bool, time.Time, time.Duration, func(string, string) bool) []Candidate {
	return nil
}
func (w *fenceWithdrawals) VerifyDeparture(Candidate, []time.Duration, func(string, string) (bool, bool, bool), func(Candidate) (bool, bool), func(string, string) bool, func(string, string, func(time.Time) bool)) {
}

func (w *fenceWithdrawals) MarkConsumed(sessionID, clientID string, now time.Time) {
	w.mu.Lock()
	k := sessionID + "/" + clientID
	delete(w.withdrawn, k)
	w.consumed[k] = now
	w.mu.Unlock()
}

func (w *fenceWithdrawals) MarkWithdrawn(sessionID, clientID string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := sessionID + "/" + clientID
	if _, ok := w.consumed[k]; ok {
		return false
	}
	if _, ok := w.withdrawn[k]; ok {
		return false
	}
	w.withdrawn[k] = now
	return true
}

func (w *fenceWithdrawals) MergeWithdrawn(sessionID string, keep map[string]time.Time, matchedLine func(string, string) bool, _ time.Time) []wireids.ClientMsgID {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := map[string]bool{}
	var out []wireids.ClientMsgID
	for cid := range keep {
		if matchedLine != nil && matchedLine(sessionID, cid) {
			continue
		}
		if _, ok := w.consumed[sessionID+"/"+cid]; ok {
			continue
		}
		seen[cid] = true
		out = append(out, wireids.ClientMsgID(cid))
	}
	prefix := sessionID + "/"
	for k := range w.withdrawn {
		if len(k) <= len(prefix) || k[:len(prefix)] != prefix {
			continue
		}
		cid := k[len(prefix):]
		if seen[cid] {
			continue
		}
		if matchedLine != nil && matchedLine(sessionID, cid) {
			continue
		}
		out = append(out, wireids.ClientMsgID(cid))
	}
	return out
}

func TestMarkCodexQueuedConsumedClearsDurableEchoWithdrawal(t *testing.T) {
	host := &fenceEchoHost{}
	echoes := newFenceEchoLog()
	echoes.put("s1", "cid-steered", NewEchoRecord("", time.Time{}, time.Time{}))
	withdrawals := newFenceWithdrawals()
	d := NewDriver(NewDeps(host, &sync.Mutex{}, "home", newQueueFakeCache(), withdrawals, echoes, nil, nil, nil))

	// Simulate VerifyDeparture winning the race and persisting an echo withdrawal first.
	if !d.MarkCodexQueuedWithdrawn("s1", "cid-steered") {
		t.Fatal("expected initial withdrawal to record")
	}
	if got := echoes.WithdrawnQueuedMap("s1", time.Now(), 20*time.Minute); len(got) != 1 {
		t.Fatalf("expected echo withdrawal before Send-now, got %v", got)
	}

	// Send-now records consumption: durable echo withdrawal must be cleared and notified.
	d.MarkCodexQueuedConsumed("s1", "cid-steered")
	rec, ok := echoes.Record("s1", "cid-steered")
	if !ok || !rec.Withdrawn().IsZero() || rec.Consumed().IsZero() {
		t.Fatalf("echo record after MarkCodexQueuedConsumed = %+v (ok=%v), want zero withdrawn + non-zero consumed", rec, ok)
	}
	if got := echoes.WithdrawnQueuedMap("s1", time.Now(), 20*time.Minute); len(got) != 0 {
		t.Fatalf("echo WithdrawnQueuedMap leaked consumed item: %v", got)
	}
	host.mu.Lock()
	lastNotified := host.notified[len(host.notified)-1]
	host.mu.Unlock()
	if !lastNotified.Withdrawn().IsZero() || lastNotified.Consumed().IsZero() {
		t.Fatalf("last NotifyEcho = %+v, want consumed superseding withdrawal", lastNotified)
	}

	// Simulate a node restart (fresh empty in-memory withdrawal tracker, restored durable echo log):
	// the consumed message must NEVER reappear as withdrawn.
	restarted := NewDriver(NewDeps(host, &sync.Mutex{}, "home", newQueueFakeCache(), newFenceWithdrawals(), echoes, nil, nil, nil))
	if got := restarted.WithdrawnQueuedIDs("s1"); len(got) != 0 {
		t.Fatalf("restarted driver re-projected consumed message as withdrawn: %v", got)
	}
	if echoes.HasExpected("s1", "cid-steered") {
		t.Fatal("consumed echo must not be re-tracked as a pending queued withdrawal candidate")
	}
	if inT, alreadyW, readable := restarted.codexQueuedItemInTranscript("s1", "cid-steered"); !inT || alreadyW || !readable {
		t.Fatalf("codexQueuedItemInTranscript(consumed) = (%v,%v,%v), want (true,false,true)", inT, alreadyW, readable)
	}
}

func TestMarkCodexQueuedWithdrawnFencedByCommitCallback(t *testing.T) {
	host := &fenceEchoHost{}
	echoes := newFenceEchoLog()
	echoes.put("s1", "cid-requeued", NewEchoRecord("", time.Time{}, time.Time{}))
	withdrawals := newFenceWithdrawals()
	d := NewDriver(NewDeps(host, &sync.Mutex{}, "home", newQueueFakeCache(), withdrawals, echoes, nil, nil, nil))

	// Rejected commit callback (stale token after concurrent NoteQueued) must NOT touch echoes.
	if d.markCodexQueuedWithdrawn("s1", "cid-requeued", func(time.Time) bool { return false }) {
		t.Fatal("rejected commit callback reported withdrawal")
	}
	if rec, ok := echoes.Record("s1", "cid-requeued"); !ok || !rec.Withdrawn().IsZero() {
		t.Fatalf("rejected commit polluted echo record: %+v", rec)
	}
	host.mu.Lock()
	notifiedCount := len(host.notified)
	host.mu.Unlock()
	if notifiedCount != 0 {
		t.Fatalf("rejected commit emitted %d echo notifications, want 0", notifiedCount)
	}
}

func TestRapidCodexQueuedConsumedVsWithdrawnEchoInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		host := &fenceEchoHost{}
		echoes := newFenceEchoLog()
		echoes.put("s1", "cid", NewEchoRecord("", time.Time{}, time.Time{}))
		d := NewDriver(NewDeps(host, &sync.Mutex{}, "home", newQueueFakeCache(), newFenceWithdrawals(), echoes, nil, nil, nil))

		consumedEver := false
		steps := rapid.IntRange(1, 15).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0:
				d.MarkCodexQueuedWithdrawn("s1", "cid")
			case 1:
				d.MarkCodexQueuedConsumed("s1", "cid")
				consumedEver = true
			case 2:
				d.markCodexQueuedWithdrawn("s1", "cid", func(time.Time) bool { return false })
			case 3:
				d.markCodexQueuedWithdrawn("s1", "cid", func(now time.Time) bool {
					return d.codexWithdrawals.MarkWithdrawn("s1", "cid", now)
				})
			}
			if consumedEver {
				restarted := NewDriver(NewDeps(host, &sync.Mutex{}, "home", newQueueFakeCache(), newFenceWithdrawals(), echoes, nil, nil, nil))
				if got := restarted.WithdrawnQueuedIDs("s1"); len(got) != 0 {
					rt.Fatalf("after consumption, restarted driver projected withdrawn IDs %v", got)
				}
			}
		}
	})
}
