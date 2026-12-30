package tokens

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOldConnectionReplyCannotConfirmNewList(t *testing.T) {
	ctx := context.Background()
	t0 := time.Unix(100, 0)
	t1 := t0.Add(time.Second)

	var mu sync.Mutex
	writes := 0
	entered := make(chan struct{}, 2)
	releaseFirst := make(chan struct{})
	finished := make(chan struct{})

	var wg sync.WaitGroup
	start := func(run func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run()
		}()
	}
	waitIdle := func() {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("token reconcile loop did not finish")
		}
	}

	s := New(
		func() context.Context { return ctx },
		func(context.Context, string, time.Time) ([]proto.Session, error) {
			return []proto.Session{{SessionID: "s1", PaneID: "p1", Status: proto.StatusWorking}}, nil
		},
		func(_ string, rows []Row) map[string]map[string]string {
			return map[string]map[string]string{"s1": {"persona_todo": "title"}}
		},
		func(_ context.Context, _ string, _ map[string]map[string]string) error {
			mu.Lock()
			writes++
			n := writes
			mu.Unlock()
			entered <- struct{}{}
			if n == 1 {
				<-releaseFirst
			}
			if n == 2 {
				close(finished)
			}
			return nil
		},
		t.Logf,
		start,
	)

	rows := []Row{{sessionID: "s1", paneID: "p1", status: proto.StatusWorking, spaceKind: "herdr"}}
	s.Reconcile("m", t0, rows)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first send did not start")
	}

	// The node reconnects with the same list while the first send is still in flight.
	s.Reconcile("m", t1, rows)
	close(releaseFirst)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("new connection did not send its own confirmation")
	}
	<-finished
	waitIdle()

	m := s.tokens["m"]
	m.mu.Lock()
	connected := m.connected
	told := m.told
	m.mu.Unlock()
	if !connected.Equal(t1) {
		t.Fatalf("connected = %v, want %v", connected, t1)
	}
	if !told {
		t.Fatal("new connection was not acknowledged by its own send")
	}
	mu.Lock()
	gotCalls := writes
	mu.Unlock()
	if gotCalls != 2 {
		t.Fatalf("token writes = %d, want one per connection; the old reply must not confirm the new list", gotCalls)
	}
}

func TestRowsNeverNilForEmptyList(t *testing.T) {
	if got := Rows(nil); got == nil {
		t.Fatal("Rows(nil) must be a non-nil empty slice")
	}
	if got := Rows([]proto.Session{}); got == nil || len(got) != 0 {
		t.Fatalf("Rows(empty) = %#v, want non-nil empty", got)
	}
}

func TestReconcileCopiesRowsAndExpectedMap(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var sent []map[string]map[string]string
	sends := 0
	var returned []map[string]map[string]string
	var receivedRows []Row

	// want is the real target the expected callback reports; every invocation returns an independent copy.
	want := map[string]map[string]string{"s1": {"k": "v"}}

	var wg sync.WaitGroup
	start := func(run func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run()
		}()
	}
	waitIdle := func() {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("token reconcile loop did not finish")
		}
	}

	s := New(
		func() context.Context { return ctx },
		nil,
		func(_ string, rows []Row) map[string]map[string]string {
			receivedRows = rows
			if len(rows) > 0 {
				rows[0] = Row{} // mutate the slice handed to the callback
			}
			out := cloneTokens(want)
			returned = append(returned, out)
			return out
		},
		func(_ context.Context, _ string, m map[string]map[string]string) error {
			mu.Lock()
			sends++
			sent = append(sent, m)
			mu.Unlock()
			return nil
		},
		t.Logf,
		start,
	)

	original := []Row{{sessionID: "s1", status: proto.StatusWorking}}
	s.Reconcile("m", time.Unix(100, 0), original)
	waitIdle()

	mu.Lock()
	if sends != 1 {
		mu.Unlock()
		t.Fatalf("sends = %d, want one", sends)
	}
	if len(sent) != 1 {
		mu.Unlock()
		t.Fatalf("sent maps = %d, want one", len(sent))
	}
	sentMap := sent[0]
	mu.Unlock()

	// Mutate every copy the first round handed out after the loop finished.
	original[0] = Row{}
	returned[0]["s1"]["k"] = "mutated"
	returned[0]["s1"]["extra"] = "x"
	sentMap["s1"]["k"] = "send-mutated"
	sentMap["s1"]["sent"] = "y"

	m := s.tokens["m"]
	m.mu.Lock()
	stored := append([]Row(nil), m.sessions...)
	last := m.last
	m.mu.Unlock()

	if len(stored) != 1 || stored[0].sessionID != "s1" {
		t.Fatalf("stored sessions changed through the caller slice: %+v", stored)
	}
	if len(receivedRows) != 1 || receivedRows[0].sessionID != "" {
		t.Fatalf("the callback's own slice was not mutated as set up: %+v", receivedRows)
	}
	if last["s1"]["k"] != "v" || len(last["s1"]) != 1 {
		t.Fatalf("confirmed map aliases a mutable copy: %+v", last)
	}

	// A nil-list reconciliation recomputes the unchanged target: nothing is sent again.
	s.Reconcile("m", time.Time{}, nil)
	waitIdle()
	mu.Lock()
	gotSends := sends
	mu.Unlock()
	if gotSends != 1 {
		t.Fatalf("sends after an unchanged target = %d, want one", gotSends)
	}

	// Once the real target equals the tampered content, the next reconciliation must send it.
	want = map[string]map[string]string{"s1": {"k": "mutated", "extra": "x"}}
	s.Reconcile("m", time.Time{}, nil)
	waitIdle()
	mu.Lock()
	gotSends = sends
	mu.Unlock()
	if gotSends != 2 {
		t.Fatalf("sends after the target changed = %d, want two", gotSends)
	}

	m.mu.Lock()
	last = m.last
	m.mu.Unlock()
	if last["s1"]["k"] != "mutated" || last["s1"]["extra"] != "x" {
		t.Fatalf("confirmed map after the changed target = %+v", last)
	}
}
