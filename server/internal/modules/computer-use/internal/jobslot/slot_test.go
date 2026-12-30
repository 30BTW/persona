package jobslot

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSlotConcurrentStartHasOneOwner proves the running check and the publish
// happen in one critical section: when many starts race for an idle slot,
// exactly one wins, the run function executes once, and the others are
// refused with the same in-progress message.
func TestSlotConcurrentStartHasOneOwner(t *testing.T) {
	t.Parallel()

	var slot Slot
	var started atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	finished := make(chan struct{})
	run := func(ctx context.Context, _ func(string)) error {
		started.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	then := func() { close(finished) }

	const contenders = 16
	gate := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, contenders)
	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			errs <- slot.Start("install", run, then)
		}()
	}
	close(gate)
	wg.Wait()
	close(errs)

	won := 0
	rejected := 0
	for err := range errs {
		if err == nil {
			won++
			continue
		}
		if want := "正在安装，等它做完"; err.Error() != want {
			t.Fatalf("refusal = %q, want %q", err.Error(), want)
		}
		rejected++
	}
	if won != 1 {
		t.Fatalf("won %d starts, want exactly 1", won)
	}
	if rejected != contenders-1 {
		t.Fatalf("refused %d starts, want %d", rejected, contenders-1)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("winning job did not start")
	}
	if got := started.Load(); got != 1 {
		t.Fatalf("run started %d times, want exactly 1", got)
	}

	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("winning job did not finish after release")
	}
	if job := slot.Current(); job == nil || job.State != "done" {
		t.Fatalf("current job = %+v, want done", job)
	}
	slot.Reset()
}
