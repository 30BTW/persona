package taskapp_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDeliverableFlightKeySeparatesDistinctSnapshots(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Second)
	a1 := []taskapp.DeliverableAgentKey{taskapp.NewDeliverableAgentKey("box", "s1", t0, "/repo")}
	a2 := []taskapp.DeliverableAgentKey{taskapp.NewDeliverableAgentKey("box", "s2", t0, "/repo")}

	base := taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_a", "notes", "working", "sup_1", nil, a1)
	if base != taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_a", "notes", "working", "sup_1", nil, a1) {
		t.Fatal("key must be deterministic")
	}
	cases := []struct {
		name string
		key  string
	}{
		{"taskID", taskapp.DeliverableFlightKey("todo_2", t0, t0, nil, "conv_a", "notes", "working", "sup_1", nil, a1)},
		{"updatedAt", taskapp.DeliverableFlightKey("todo_1", t1, t0, nil, "conv_a", "notes", "working", "sup_1", nil, a1)},
		{"reopenedStart", taskapp.DeliverableFlightKey("todo_1", t0, t1, nil, "conv_a", "notes", "working", "sup_1", nil, a1)},
		{"doneAt", taskapp.DeliverableFlightKey("todo_1", t0, t0, &t1, "conv_a", "notes", "working", "sup_1", nil, a1)},
		{"origin", taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_b", "notes", "working", "sup_1", nil, a1)},
		{"notes", taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_a", "other", "working", "sup_1", nil, a1)},
		{"supervisionState", taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_a", "notes", "user_check", "sup_1", nil, a1)},
		{"supervisor", taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_a", "notes", "working", "sup_2", nil, a1)},
		{"reviewCutoff", taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_a", "notes", "working", "sup_1", &t1, a1)},
		{"agents", taskapp.DeliverableFlightKey("todo_1", t0, t0, nil, "conv_a", "notes", "working", "sup_1", nil, a2)},
	}
	for _, tc := range cases {
		if tc.key == base {
			t.Errorf("%s change aliased base key", tc.name)
		}
	}
}

func TestDeliverableFlightCoalescesSameKeyAndClonesSlices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var flight taskapp.DeliverableFlight
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32

		const callers = 4
		results := make([][]assistantwire.TodoClosingProducts, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], _ = flight.Do(t.Context(), "k1", t.Context(), 5*time.Second, func(ctx context.Context) []assistantwire.TodoClosingProducts {
					if calls.Add(1) == 1 {
						close(started)
					}
					<-release
					return []assistantwire.TodoClosingProducts{{Text: "report.pdf", MachineID: "box", SessionID: "s1"}}
				})
			}(i)
		}

		<-started
		// Wait until every caller goroutine is durably parked on the shared flight before releasing.
		synctest.Wait()
		close(release)
		wg.Wait()

		if got := calls.Load(); got != 1 {
			t.Fatalf("RPC calls=%d, want 1", got)
		}
		for i := range callers {
			if len(results[i]) != 1 || results[i][0].Text != "report.pdf" {
				t.Fatalf("caller %d got %+v", i, results[i])
			}
		}
		// Mutating one caller's result must not mutate another caller's slice.
		results[0][0].Text = "mutated"
		if results[1][0].Text != "report.pdf" {
			t.Fatal("callers aliased the same slice backing array")
		}
	})
}

func TestDeliverableFlightDifferentKeysRunIndependently(t *testing.T) {
	var flight taskapp.DeliverableFlight
	bothEntered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32

	run := func(key, text string) <-chan []assistantwire.TodoClosingProducts {
		out := make(chan []assistantwire.TodoClosingProducts, 1)
		go func() {
			got, _ := flight.Do(t.Context(), key, t.Context(), 5*time.Second, func(ctx context.Context) []assistantwire.TodoClosingProducts {
				calls.Add(1)
				bothEntered <- struct{}{}
				<-release
				return []assistantwire.TodoClosingProducts{{Text: text}}
			})
			out <- got
		}()
		return out
	}

	c1 := run("k-v1", "v1")
	c2 := run("k-v2", "v2")
	// Both keys must enter concurrently before release is closed (proving independence).
	<-bothEntered
	<-bothEntered
	close(release)

	r1, r2 := <-c1, <-c2
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
	if len(r1) != 1 || r1[0].Text != "v1" || len(r2) != 1 || r2[0].Text != "v2" {
		t.Fatalf("got r1=%+v r2=%+v", r1, r2)
	}
}

func TestDeliverableFlightOneCancelledWaiterDoesNotBreakOtherWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var flight taskapp.DeliverableFlight
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		var sharedCanceled atomic.Bool

		ctx1, cancel1 := context.WithCancel(t.Context())
		defer cancel1()

		c1Done := make(chan []assistantwire.TodoClosingProducts, 1)
		go func() {
			got, _ := flight.Do(ctx1, "k-cancel", t.Context(), 5*time.Second, func(sharedCtx context.Context) []assistantwire.TodoClosingProducts {
				if calls.Add(1) == 1 {
					close(started)
				}
				select {
				case <-release:
				case <-sharedCtx.Done():
					sharedCanceled.Store(true)
					return nil
				}
				return []assistantwire.TodoClosingProducts{{Text: "kept-alive"}}
			})
			c1Done <- got
		}()

		<-started

		c2Done := make(chan []assistantwire.TodoClosingProducts, 1)
		go func() {
			got, _ := flight.Do(t.Context(), "k-cancel", t.Context(), 5*time.Second, func(sharedCtx context.Context) []assistantwire.TodoClosingProducts {
				calls.Add(1)
				return []assistantwire.TodoClosingProducts{{Text: "unexpected-second-rpc"}}
			})
			c2Done <- got
		}()

		// Wait until caller 2 has joined the shared flight and parked on select before cancelling caller 1.
		synctest.Wait()
		cancel1()
		got1 := <-c1Done
		if len(got1) != 0 {
			t.Fatalf("cancelled caller 1 got %+v, want empty", got1)
		}

		close(release)
		got2 := <-c2Done
		if sharedCanceled.Load() {
			t.Fatal("cancelling one waiter aborted the shared RPC while another waiter was live")
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d, want 1", calls.Load())
		}
		if len(got2) != 1 || got2[0].Text != "kept-alive" {
			t.Fatalf("live caller 2 got %+v, want kept-alive", got2)
		}
	})
}

func TestDeliverableFlightAllWaitersCancelledCancelsSharedRPC(t *testing.T) {
	var flight taskapp.DeliverableFlight
	started := make(chan struct{})
	rpcCanceled := make(chan struct{})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan []assistantwire.TodoClosingProducts, 1)
	go func() {
		got, _ := flight.Do(ctx, "k-all-cancel", t.Context(), 5*time.Second, func(sharedCtx context.Context) []assistantwire.TodoClosingProducts {
			close(started)
			<-sharedCtx.Done()
			close(rpcCanceled)
			return nil
		})
		done <- got
	}()

	<-started
	cancel()
	<-done
	<-rpcCanceled

	// A subsequent caller on the same key must start a fresh RPC instead of joining the canceled flight.
	fresh, _ := flight.Do(t.Context(), "k-all-cancel", t.Context(), 5*time.Second, func(sharedCtx context.Context) []assistantwire.TodoClosingProducts {
		return []assistantwire.TodoClosingProducts{{Text: "fresh"}}
	})
	if len(fresh) != 1 || fresh[0].Text != "fresh" {
		t.Fatalf("fresh caller got %+v, want fresh", fresh)
	}
}
