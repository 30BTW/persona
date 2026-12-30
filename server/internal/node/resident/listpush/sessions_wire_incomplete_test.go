// Package listpush owns the session list bytes the hub last received, patch bases,
// answer epochs, incomplete-list throttling and coalesced build scheduling.
//
//persona:layer application
package listpush

import (
	"bytes"
	"context"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeIncompleteClock struct {
	mu      sync.Mutex
	now     time.Time
	pending []fakeIncompleteTimer
}

type fakeIncompleteTimer struct {
	at        time.Time
	fn        func()
	cancelled bool
}

func newFakeIncompleteClock(t0 time.Time) *fakeIncompleteClock {
	return &fakeIncompleteClock{now: t0}
}

func (c *fakeIncompleteClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeIncompleteClock) After(d time.Duration, fn func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	idx := len(c.pending)
	c.pending = append(c.pending, fakeIncompleteTimer{at: c.now.Add(d), fn: fn})
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.pending[idx].cancelled {
			return false
		}
		c.pending[idx].cancelled = true
		return true
	}
}

func (c *fakeIncompleteClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	target := c.now
	var due []func()
	for i := range c.pending {
		if !c.pending[i].cancelled && !c.pending[i].at.After(target) {
			c.pending[i].cancelled = true
			due = append(due, c.pending[i].fn)
		}
	}
	c.mu.Unlock()
	for _, fn := range due {
		fn()
	}
}

func TestSentListIncompleteBackoffAndTrailingCoalesce(t *testing.T) {
	clk := newFakeIncompleteClock(sentListT0)
	var s SentList
	s.SetIncompleteThrottle(5*time.Second, 20*time.Second, clk.Now, clk.After)
	w := &sentWireRec{}
	peer := rpc.New("n", w)
	list := sentTestRows(4)

	// 1. First incomplete list goes out immediately (backoff arms 5s window).
	s.Send(peer, list, true, true, false, nil, 0)
	if got := len(w.changed()); got != 1 {
		t.Fatalf("first incomplete send wrote %d events, want 1", got)
	}

	// 2. Five distinct incomplete updates inside the 5s window coalesce into zero immediate writes.
	for i := 1; i <= 5; i++ {
		clk.Advance(500 * time.Millisecond)
		next := slices.Clone(list)
		next[0].Title = "Incomplete burst " + string(rune('0'+i))
		s.Send(peer, next, true, true, false, nil, 0)
	}
	if got := len(w.changed()); got != 1 {
		t.Fatalf("burst inside backoff window wrote %d events, want 1", got)
	}

	// 3. Advancing past the 5s window flushes one trailing event with the LATEST burst state.
	clk.Advance(3 * time.Second)
	got := w.changed()
	if len(got) != 2 {
		t.Fatalf("after 5s backoff wrote %d events, want 2", len(got))
	}
	if !bytes.Contains(got[1], []byte("Incomplete burst 5")) || !bytes.Contains(got[1], []byte(`"incomplete":true`)) {
		t.Fatalf("trailing flush did not carry latest incomplete state: %s", got[1])
	}

	// 4. Next backoff window doubled to 10s: update at +6s stays deferred until +10s.
	clk.Advance(6 * time.Second)
	next := slices.Clone(list)
	next[0].Title = "Incomplete burst 6"
	s.Send(peer, next, true, true, false, nil, 0)
	if len(w.changed()) != 2 {
		t.Fatalf("update at +6s inside 10s backoff wrote immediately: %d", len(w.changed()))
	}
	clk.Advance(4 * time.Second)
	got = w.changed()
	if len(got) != 3 || !bytes.Contains(got[2], []byte("Incomplete burst 6")) {
		t.Fatalf("after 10s backoff got %d events: %q", len(got), got)
	}
}

func TestSentListIncompleteRecoveryFlushesImmediately(t *testing.T) {
	clk := newFakeIncompleteClock(sentListT0)
	var s SentList
	s.SetIncompleteThrottle(5*time.Second, 30*time.Second, clk.Now, clk.After)
	w := &sentWireRec{}
	peer := rpc.New("n", w)
	list := sentTestRows(3)

	// Send first incomplete, then queue a throttled incomplete update.
	s.Send(peer, list, true, true, false, nil, 0)
	pending := slices.Clone(list)
	pending[0].Title = "Deferred incomplete"
	s.Send(peer, pending, true, true, false, nil, 0)
	if len(w.changed()) != 1 {
		t.Fatalf("expected 1 event before recovery, got %d", len(w.changed()))
	}

	// Becoming complete cancels the deferred incomplete flush, resets backoff, and sends immediately.
	complete := slices.Clone(list)
	complete[0].Title = "Recovered complete"
	s.Send(peer, complete, false, true, false, nil, 0)
	got := w.changed()
	if len(got) != 2 {
		t.Fatalf("complete recovery wrote %d events, want 2", len(got))
	}
	if bytes.Contains(got[1], []byte(`"incomplete"`)) || !bytes.Contains(got[1], []byte("Recovered complete")) {
		t.Fatalf("recovery event malformed: %s", got[1])
	}

	// Advancing past the cancelled timer must NOT flush the superseded incomplete payload.
	clk.Advance(10 * time.Second)
	if len(w.changed()) != 2 {
		t.Fatalf("cancelled trailing timer leaked stale incomplete event: %d", len(w.changed()))
	}
}

func TestSentListIncompleteResetForgetAndPeerChange(t *testing.T) {
	clk := newFakeIncompleteClock(sentListT0)
	var s SentList
	s.SetIncompleteThrottle(5*time.Second, 30*time.Second, clk.Now, clk.After)
	w := &sentWireRec{}
	peer1 := rpc.New("n1", w)
	list := sentTestRows(2)

	// Initial incomplete send + deferred second send.
	s.Send(peer1, list, true, true, false, nil, 0)
	second := slices.Clone(list)
	second[0].Title = "Deferred"
	s.Send(peer1, second, true, true, false, nil, 0)

	// Reset clears backoff and cancels pending timer, so next incomplete send goes immediately.
	s.Reset()
	s.Send(peer1, second, true, true, false, nil, 0)
	if len(w.changed()) != 2 {
		t.Fatalf("after Reset expected immediate send (2 total), got %d", len(w.changed()))
	}

	// Forget advances epoch, bypassing previous throttle window immediately.
	third := slices.Clone(list)
	third[0].Title = "After forget"
	s.Forget()
	s.Send(peer1, third, true, true, false, nil, 0)
	if len(w.changed()) != 3 {
		t.Fatalf("after Forget expected immediate send (3 total), got %d", len(w.changed()))
	}

	// Reconnect on a new peer also bypasses throttle immediately.
	w2 := &sentWireRec{}
	peer2 := rpc.New("n2", w2)
	s.Send(peer2, third, true, true, false, nil, 0)
	if len(w2.changed()) != 1 {
		t.Fatalf("on new peer expected immediate send, got %d", len(w2.changed()))
	}
}

func TestSentListIncompleteTrailingFlushDuringAnswering(t *testing.T) {
	clk := newFakeIncompleteClock(sentListT0)
	var s SentList
	s.SetIncompleteThrottle(5*time.Second, 30*time.Second, clk.Now, clk.After)
	w := &sentWireRec{}
	peer := rpc.New("n", w)
	list := sentTestRows(3)

	// 1. Send initial incomplete snapshot, then queue a deferred incomplete update.
	s.Send(peer, list, true, true, false, nil, 0)
	queued := slices.Clone(list)
	queued[0].Title = "Queued before answering"
	s.Send(peer, queued, true, true, false, nil, 0)
	if len(w.changed()) != 1 {
		t.Fatalf("expected 1 event before trailing flush, got %d", len(w.changed()))
	}

	// 2. Start an in-flight sessions.list answer (s.pending > 0, epoch unchanged)
	// and fire the trailing flush timer while Answering is still in flight.
	// The trailing snapshot must NOT be dropped.
	ctx, cancel := context.WithCancel(context.Background())
	s.Answering(ctx)
	clk.Advance(5 * time.Second)
	got := w.changed()
	if len(got) != 2 {
		cancel()
		t.Fatalf("trailing flush dropped while Answering in flight: wrote %d events, want 2", len(got))
	}
	if !bytes.Contains(got[1], []byte("Queued before answering")) {
		cancel()
		t.Fatalf("trailing flush during Answering missing latest payload: %s", got[1])
	}
	cancel()
}

func TestSentListIncompleteConcurrentRace(t *testing.T) {
	clk := newFakeIncompleteClock(sentListT0)
	var s SentList
	s.SetIncompleteThrottle(time.Second, 4*time.Second, clk.Now, clk.After)
	peer := rpc.New("n", io.Discard)

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			list := sentTestRows(8)
			for i := range 60 {
				list[0].Rev = int64(id*100 + i)
				switch (id + i) % 5 {
				case 0:
					s.Send(peer, list, true, true, false, nil, 0)
				case 1:
					s.Send(peer, list, false, true, false, nil, 0)
				case 2:
					clk.Advance(500 * time.Millisecond)
				case 3:
					s.Forget()
				default:
					s.Reset()
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkSentListIncompleteBurst(b *testing.B) {
	clk := newFakeIncompleteClock(sentListT0)
	var s SentList
	s.SetIncompleteThrottle(5*time.Second, 30*time.Second, clk.Now, clk.After)
	w := &sentWireRec{}
	peer := rpc.New("n", w)
	list := sentTestRows(120)
	s.Send(peer, list, true, true, false, nil, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		list[0].Rev++
		s.Send(peer, list, true, true, false, nil, 0)
	}
	if got := len(w.changed()); got != 1 {
		b.Fatalf("incomplete burst inside backoff window wrote %d events, want 1", got)
	}
}
