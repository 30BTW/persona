package records

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func TestInventoryLoadSharesFailureAndAllowsFreshRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate InventoryLoad
		var calls int
		loaded := false
		ready := func() bool { return loaded }
		blocked := make(chan struct{})
		failure := errors.New("stage read failed")
		load := func(context.Context) error { calls++; <-blocked; return failure }
		results := make(chan error, 10)
		for range 10 {
			go func() { _, err := LoadOnce(t.Context(), &gate, ready, load); results <- err }()
		}
		synctest.Wait()
		close(blocked)
		for range 10 {
			if err := <-results; !errors.Is(err, failure) {
				t.Fatal(err)
			}
		}
		if calls != 1 {
			t.Fatalf("one failed startup was repeated %d times", calls)
		}
		ok, err := LoadOnce(t.Context(), &gate, ready, func(context.Context) error { loaded = true; return nil })
		if !ok || err != nil {
			t.Fatalf("retry: %v %v", ok, err)
		}
	})
}

func TestInventoryLoadCanceledWaiterLeavesBeforeLeader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate InventoryLoad
		ready := func() bool { return false }
		blocked := make(chan struct{})
		defer close(blocked)
		go LoadOnce(t.Context(), &gate, ready, func(context.Context) error { <-blocked; return errors.New("offline") })
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := LoadOnce(ctx, &gate, ready, func(context.Context) error { t.Error("canceled waiter retried"); return nil })
			done <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		default:
			t.Error("canceled request still waiting on inventory")
		}
	})
}

func TestInventoryLoadOptionalProjectionDoesNotQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate InventoryLoad
		ready := func() bool { return false }
		release := make(chan struct{})
		defer close(release)
		go LoadOnce(t.Context(), &gate, ready, func(context.Context) error { <-release; return errors.New("unavailable") })
		synctest.Wait()
		leader, err := LoadOnce(OptionalInventory(t.Context()), &gate, ready, func(context.Context) error { t.Fatal("duplicate inventory read"); return nil })
		if leader || !errors.Is(err, ErrInventoryBusy) {
			t.Fatalf("optional read = %v, %v", leader, err)
		}
	})
}
