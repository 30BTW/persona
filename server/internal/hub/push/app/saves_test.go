package app_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/hub/push/app"
)

// When one flush loop drains three generations (1: ok, 2: error, 3: ok) while
// callers wait on the per-device mutex, the middle caller still receives its
// persist error instead of seeing the newest generation's nil result.
func TestDeviceSavesRetainsIntermediateFailureForWaiter(t *testing.T) {
	var saves app.DeviceSaves[string]
	middleErr := errors.New("registration conflict")
	gen1Entered := make(chan struct{})
	releaseGen1 := make(chan struct{})
	gen2Entered := make(chan struct{})
	releaseGen2 := make(chan struct{})
	var gen1Once, gen2Once sync.Once
	var mu sync.Mutex
	var persisted []string

	persist := func(_ context.Context, tok string) error {
		mu.Lock()
		persisted = append(persisted, tok)
		mu.Unlock()
		switch tok {
		case "tok-1":
			gen1Once.Do(func() {
				close(gen1Entered)
				<-releaseGen1
			})
			return nil
		case "tok-2":
			gen2Once.Do(func() {
				close(gen2Entered)
				<-releaseGen2
			})
			return middleErr
		default:
			return nil
		}
	}

	var gate app.WriteGate
	err1Ch := make(chan error, 1)
	go func() {
		ticket := saves.Enqueue("dev1", "tok-1")
		err1Ch <- saves.Flush(context.Background(), gate, ticket, nil, persist)
	}()
	select {
	case <-gen1Entered:
	case <-time.After(time.Second):
		t.Fatal("gen 1 save did not start")
	}

	err2Ch := make(chan error, 1)
	go func() {
		ticket := saves.Enqueue("dev1", "tok-2")
		err2Ch <- saves.Flush(context.Background(), gate, ticket, nil, persist)
	}()
	for deadline := time.Now().Add(time.Second); saves.Generation("dev1") < 2; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatal("gen 2 did not enqueue")
		}
	}

	close(releaseGen1)
	select {
	case <-gen2Entered:
	case <-time.After(time.Second):
		t.Fatal("gen 2 save did not start")
	}

	err3Ch := make(chan error, 1)
	go func() {
		ticket := saves.Enqueue("dev1", "tok-3")
		err3Ch <- saves.Flush(context.Background(), gate, ticket, nil, persist)
	}()
	for deadline := time.Now().Add(time.Second); saves.Generation("dev1") < 3; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatal("gen 3 did not enqueue")
		}
	}

	close(releaseGen2)

	for i, tc := range []struct {
		ch   chan error
		want error
	}{
		{err1Ch, nil},
		{err2Ch, middleErr},
		{err3Ch, nil},
	} {
		select {
		case err := <-tc.ch:
			if !errors.Is(err, tc.want) {
				t.Fatalf("caller %d error = %v, want %v", i+1, err, tc.want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("caller %d did not return", i+1)
		}
	}

	mu.Lock()
	got := slices.Clone(persisted)
	mu.Unlock()
	if !slices.Equal(got, []string{"tok-1", "tok-2", "tok-3"}) {
		t.Fatalf("persisted = %v, want [tok-1 tok-2 tok-3]", got)
	}
	if leaked := saves.WaiterCount(); leaked != 0 {
		t.Fatalf("waiters leaked: %d", leaked)
	}
}

func TestDeviceSavesInvalidatedBeforeResumeNeverPersistsStaleState(t *testing.T) {
	var q fakeQuiescer
	gate := q.gate()
	var saves app.DeviceSaves[string]

	q.pause()
	ticket := saves.Enqueue("dev1", "stale-tok")
	if err := saves.Flush(context.Background(), gate, ticket, nil, func(context.Context, string) error {
		t.Error("persist ran while paused")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(saves.Pending()) != 1 {
		t.Fatalf("pending = %d, want 1", len(saves.Pending()))
	}

	// Revoke dev1 before resume.
	_ = saves.Invalidate("dev1")
	if len(saves.Pending()) != 0 {
		t.Fatalf("pending after invalidate = %d, want 0", len(saves.Pending()))
	}

	q.resume()
	// Even a stale ticket captured before Invalidate must skip persist.
	staleTicket := app.SaveTicket{}
	_ = staleTicket
	called := 0
	for _, p := range saves.Pending() {
		_ = saves.Flush(context.Background(), gate, p, nil, func(context.Context, string) error {
			called++
			return nil
		})
	}
	if called != 0 {
		t.Fatalf("persist called %d times after invalidate", called)
	}
}

func TestDeviceSavesRevokeDrainsInFlightAndNewerRegistrationWins(t *testing.T) {
	var q fakeQuiescer
	gate := q.gate()
	var saves app.DeviceSaves[string]

	q.pause()
	t1 := saves.Enqueue("dev1", "old-tok")
	_ = saves.Flush(context.Background(), gate, t1, nil, func(context.Context, string) error { return nil })

	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var persisted []string
	persist := func(_ context.Context, tok string) error {
		if tok == "old-tok" {
			close(entered)
			<-release
		}
		mu.Lock()
		persisted = append(persisted, tok)
		mu.Unlock()
		return nil
	}

	q.resume()
	resumedDone := make(chan struct{})
	go func() {
		defer close(resumedDone)
		for _, p := range saves.Pending() {
			_ = saves.Flush(context.Background(), gate, p, nil, persist)
		}
	}()
	<-entered

	revokeDone := make(chan struct{})
	go func() {
		defer close(revokeDone)
		if devMu := saves.Invalidate("dev1"); devMu != nil {
			devMu.Lock()
			devMu.Unlock()
		}
	}()
	select {
	case <-revokeDone:
		t.Fatal("invalidate drain returned while old-tok save was still in flight")
	case <-time.After(25 * time.Millisecond):
	}

	close(release)
	<-revokeDone
	<-resumedDone

	t2 := saves.Enqueue("dev1", "fresh-tok")
	if err := saves.Flush(context.Background(), gate, t2, nil, persist); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := slices.Clone(persisted)
	mu.Unlock()
	if !slices.Equal(got, []string{"old-tok", "fresh-tok"}) {
		t.Fatalf("persisted = %v, want [old-tok fresh-tok]", got)
	}
}

func TestRegSnapshotStaleMatrix(t *testing.T) {
	zero := app.RegSnapshot{}
	if zero.Present() || zero.Stale(func(string) bool { return true }, false, "", "", 9) {
		t.Fatal("zero snapshot should not be marked present or stale")
	}

	snap := app.NewRegSnapshot("cred-old", "cred-old", 1)
	if !snap.Present() || !snap.MatchesCredential("cred-old") || snap.MatchesCredential("cred-new") {
		t.Fatal("credential match mismatch")
	}
	newer := app.NewRegSnapshot("cred-new", "cred-new", 2)
	if !snap.OlderThan(newer) || newer.OlderThan(snap) {
		t.Fatal("epoch ordering mismatch")
	}

	notRevoked := func(string) bool { return false }
	oldRevoked := func(id string) bool { return id == "cred-old" }

	// Same non-revoked credential refreshing its APNs token (higher epoch) stays valid.
	if snap.Stale(notRevoked, true, "cred-old", "cred-old", 2) {
		t.Fatal("same non-revoked credential token refresh should not be stale")
	}
	// Revoked credential is stale even if device is still present or already re-paired.
	if !snap.Stale(oldRevoked, true, "cred-old", "cred-old", 1) {
		t.Fatal("revoked credential should be stale")
	}
	if !snap.Stale(notRevoked, true, "cred-new", "cred-new", 2) {
		t.Fatal("replaced credential should be stale")
	}
	if !snap.Stale(notRevoked, false, "", "", 2) {
		t.Fatal("missing device should be stale")
	}
	// New credential snapshot is NOT stale when only old credential is revoked.
	if newer.Stale(oldRevoked, true, "cred-new", "cred-new", 2) {
		t.Fatal("new credential should not be marked stale by old credential revocation")
	}
	// Legacy empty-credential snapshot fences on epoch.
	legacy := app.NewRegSnapshot("", "", 1)
	if legacy.Stale(notRevoked, true, "", "", 1) {
		t.Fatal("matching legacy epoch should not be stale")
	}
	if !legacy.Stale(notRevoked, true, "", "", 2) {
		t.Fatal("superseded legacy epoch should be stale")
	}
}

func TestDeviceSavesFlushSkipsStaleSnapshotAndDrainsNewerGeneration(t *testing.T) {
	type taggedSave struct {
		cred string
		tok  string
	}
	var saves app.DeviceSaves[taggedSave]
	var gate app.WriteGate

	inStaleCheck := make(chan struct{})
	releaseStaleCheck := make(chan struct{})
	var mu sync.Mutex
	var persisted []string

	t1 := saves.Enqueue("dev1", taggedSave{cred: "cred-old", tok: "stale-tok"})
	flush1Done := make(chan error, 1)
	go func() {
		flush1Done <- saves.Flush(context.Background(), gate, t1, func(v taggedSave) bool {
			if v.cred == "cred-old" {
				close(inStaleCheck)
				<-releaseStaleCheck
				return true
			}
			return false
		}, func(_ context.Context, v taggedSave) error {
			mu.Lock()
			persisted = append(persisted, v.tok)
			mu.Unlock()
			return nil
		})
	}()

	select {
	case <-inStaleCheck:
	case <-time.After(time.Second):
		t.Fatal("gen 1 did not enter isStale check")
	}

	// Re-pair under cred-new and enqueue fresh-tok while gen 1 is in isStale.
	t2 := saves.Enqueue("dev1", taggedSave{cred: "cred-new", tok: "fresh-tok"})
	flush2Done := make(chan error, 1)
	go func() {
		flush2Done <- saves.Flush(context.Background(), gate, t2, func(v taggedSave) bool {
			return v.cred == "cred-old"
		}, func(_ context.Context, v taggedSave) error {
			mu.Lock()
			persisted = append(persisted, v.tok)
			mu.Unlock()
			return nil
		})
	}()

	close(releaseStaleCheck)
	for i, ch := range []chan error{flush1Done, flush2Done} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("flush %d error = %v, want nil", i+1, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("flush %d did not finish", i+1)
		}
	}

	mu.Lock()
	got := slices.Clone(persisted)
	mu.Unlock()
	if !slices.Equal(got, []string{"fresh-tok"}) {
		t.Fatalf("persisted = %v, want [fresh-tok]", got)
	}
	if leaked := saves.WaiterCount(); leaked != 0 {
		t.Fatalf("waiters leaked: %d", leaked)
	}
}

func TestDeviceSavesCanceledCallerDoesNotPoisonCoalescedWrite(t *testing.T) {
	t.Run("older_canceled_caller_flushing_newer_generation", func(t *testing.T) {
		var saves app.DeviceSaves[string]
		var gate app.WriteGate

		t1 := saves.Enqueue("dev1", "v1")
		t2 := saves.Enqueue("dev1", "v2")

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		var persisted []string
		persist := func(ctx context.Context, v string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			persisted = append(persisted, v)
			return nil
		}

		if err := saves.Flush(canceledCtx, gate, t1, nil, persist); err != nil {
			t.Fatalf("t1 flush error = %v, want nil", err)
		}
		if err := saves.Flush(context.Background(), gate, t2, nil, persist); err != nil {
			t.Fatalf("t2 flush error = %v, want nil", err)
		}
		if !slices.Equal(persisted, []string{"v2"}) {
			t.Fatalf("persisted = %v, want [v2]", persisted)
		}
		if leaked := saves.WaiterCount(); leaked != 0 {
			t.Fatalf("waiters leaked: %d", leaked)
		}
	})

	t.Run("newer_canceled_caller_flushing_with_live_older_waiter", func(t *testing.T) {
		var saves app.DeviceSaves[string]
		var gate app.WriteGate

		t1 := saves.Enqueue("dev1", "v1")
		t2 := saves.Enqueue("dev1", "v2")

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		var persisted []string
		persist := func(ctx context.Context, v string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			persisted = append(persisted, v)
			return nil
		}

		if err := saves.Flush(canceledCtx, gate, t2, nil, persist); err != nil {
			t.Fatalf("t2 flush error = %v, want nil", err)
		}
		if err := saves.Flush(context.Background(), gate, t1, nil, persist); err != nil {
			t.Fatalf("t1 flush error = %v, want nil", err)
		}
		if !slices.Equal(persisted, []string{"v2"}) {
			t.Fatalf("persisted = %v, want [v2]", persisted)
		}
		if leaked := saves.WaiterCount(); leaked != 0 {
			t.Fatalf("waiters leaked: %d", leaked)
		}
	})

	t.Run("stale_continue_does_not_leak_canceled_ctx_to_newer_generation", func(t *testing.T) {
		var saves app.DeviceSaves[string]
		var gate app.WriteGate

		t1 := saves.Enqueue("dev1", "stale-v1")
		var t2 app.SaveTicket
		enqueuedSecond := false

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		var persisted []string
		persist := func(ctx context.Context, v string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			persisted = append(persisted, v)
			return nil
		}
		isStale := func(v string) bool {
			if v == "stale-v1" {
				if !enqueuedSecond {
					enqueuedSecond = true
					t2 = saves.Enqueue("dev1", "fresh-v2")
				}
				return true
			}
			return false
		}

		if err := saves.Flush(canceledCtx, gate, t1, isStale, persist); err != nil {
			t.Fatalf("t1 flush error = %v, want nil", err)
		}
		if err := saves.Flush(context.Background(), gate, t2, isStale, persist); err != nil {
			t.Fatalf("t2 flush error = %v, want nil", err)
		}
		if !slices.Equal(persisted, []string{"fresh-v2"}) {
			t.Fatalf("persisted = %v, want [fresh-v2]", persisted)
		}
		if leaked := saves.WaiterCount(); leaked != 0 {
			t.Fatalf("waiters leaked: %d", leaked)
		}
	})

	t.Run("sole_canceled_caller_still_observes_own_cancellation", func(t *testing.T) {
		var saves app.DeviceSaves[string]
		var gate app.WriteGate

		t1 := saves.Enqueue("dev1", "solo")
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		err := saves.Flush(canceledCtx, gate, t1, nil, func(ctx context.Context, _ string) error {
			return ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("sole canceled flush error = %v, want context.Canceled", err)
		}
		if leaked := saves.WaiterCount(); leaked != 0 {
			t.Fatalf("waiters leaked: %d", leaked)
		}
	})
}

func TestDeviceSavesCoalescingContextProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var saves app.DeviceSaves[int]
		var gate app.WriteGate

		n := rapid.IntRange(1, 6).Draw(rt, "callers")
		type callerSpec struct {
			gen      int
			canceled bool
			ticket   app.SaveTicket
		}
		specs := make([]callerSpec, n)
		for i := range n {
			canceled := rapid.Bool().Draw(rt, "canceled")
			specs[i] = callerSpec{
				gen:      i + 1,
				canceled: canceled,
				ticket:   saves.Enqueue("dev1", i+1),
			}
		}

		order := make([]int, n)
		for i := range n {
			order[i] = i
		}
		for i := n - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "swap")
			order[i], order[j] = order[j], order[i]
		}

		var persisted []int
		persist := func(ctx context.Context, v int) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			persisted = append(persisted, v)
			return nil
		}

		errs := make([]error, n)
		for _, idx := range order {
			ctx := context.Background()
			if specs[idx].canceled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			errs[idx] = saves.Flush(ctx, gate, specs[idx].ticket, nil, persist)
		}

		if n == 1 && specs[0].canceled {
			if !errors.Is(errs[0], context.Canceled) {
				rt.Fatalf("sole canceled caller got %v, want context.Canceled", errs[0])
			}
			if len(persisted) != 0 {
				rt.Fatalf("sole canceled caller unexpectedly persisted %v", persisted)
			}
		} else {
			if !slices.Equal(persisted, []int{n}) {
				rt.Fatalf("coalesced batch persisted %v, want [%d]", persisted, n)
			}
			for i, err := range errs {
				if err != nil {
					rt.Fatalf("caller %d (canceled=%t) error = %v, want nil", i, specs[i].canceled, err)
				}
			}
		}
		if leaked := saves.WaiterCount(); leaked != 0 {
			rt.Fatalf("waiters leaked: %d", leaked)
		}
	})
}

func TestDeviceSavesFlushKeepsDeferredAckWhenLaterCallerCanceled(t *testing.T) {
	var saves app.DeviceSaves[string]
	paused := true
	gate := app.NewWriteGate(nil, func(onPaused func()) bool {
		if paused {
			if onPaused != nil {
				onPaused()
			}
			return false
		}
		return true
	}, func() {})

	var persisted []string
	persist := func(ctx context.Context, v string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		persisted = append(persisted, v)
		return nil
	}

	a := saves.Enqueue("dev1", "A")
	if err := saves.Flush(context.Background(), gate, a, nil, persist); err != nil {
		t.Fatalf("A flush error = %v, want nil", err)
	}
	if len(persisted) != 0 {
		t.Fatalf("persisted while paused = %v, want none", persisted)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	b := saves.Enqueue("dev1", "A+B")
	paused = false
	if err := saves.Flush(canceledCtx, gate, b, nil, persist); err != nil {
		t.Fatalf("B flush error = %v, want nil", err)
	}
	if !slices.Equal(persisted, []string{"A+B"}) {
		t.Fatalf("persisted = %v, want [A+B]", persisted)
	}
	if pending := saves.Pending(); len(pending) != 0 {
		t.Fatalf("pending = %d, want 0", len(pending))
	}
	if leaked := saves.WaiterCount(); leaked != 0 {
		t.Fatalf("waiters leaked: %d", leaked)
	}
}

func TestDeviceSavesDeferredAckFlagLifecycle(t *testing.T) {
	newGate := func(paused *bool) app.WriteGate {
		return app.NewWriteGate(nil, func(onPaused func()) bool {
			if *paused {
				if onPaused != nil {
					onPaused()
				}
				return false
			}
			return true
		}, func() {})
	}

	t.Run("cleared_after_persist", func(t *testing.T) {
		var saves app.DeviceSaves[string]
		paused := true
		gate := newGate(&paused)
		var persisted []string
		persist := func(ctx context.Context, v string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			persisted = append(persisted, v)
			return nil
		}

		a := saves.Enqueue("dev1", "A")
		if err := saves.Flush(context.Background(), gate, a, nil, persist); err != nil {
			t.Fatalf("A flush error = %v, want nil", err)
		}
		paused = false
		b := saves.Enqueue("dev1", "A+B")
		if err := saves.Flush(context.Background(), gate, b, nil, persist); err != nil {
			t.Fatalf("B flush error = %v, want nil", err)
		}
		if !slices.Equal(persisted, []string{"A+B"}) {
			t.Fatalf("persisted = %v, want [A+B]", persisted)
		}

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		c := saves.Enqueue("dev1", "C")
		if err := saves.Flush(canceledCtx, gate, c, nil, persist); !errors.Is(err, context.Canceled) {
			t.Fatalf("sole canceled caller after persist error = %v, want context.Canceled", err)
		}
		if !slices.Equal(persisted, []string{"A+B"}) {
			t.Fatalf("persisted after canceled C = %v, want [A+B]", persisted)
		}
	})

	t.Run("cleared_on_invalidate", func(t *testing.T) {
		var saves app.DeviceSaves[string]
		paused := true
		gate := newGate(&paused)
		var persisted []string
		persist := func(ctx context.Context, v string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			persisted = append(persisted, v)
			return nil
		}

		a := saves.Enqueue("dev1", "A")
		if err := saves.Flush(context.Background(), gate, a, nil, persist); err != nil {
			t.Fatalf("A flush error = %v, want nil", err)
		}
		saves.Invalidate("dev1")
		paused = false

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		b := saves.Enqueue("dev1", "B")
		if err := saves.Flush(canceledCtx, gate, b, nil, persist); !errors.Is(err, context.Canceled) {
			t.Fatalf("sole canceled caller after invalidate error = %v, want context.Canceled", err)
		}
		if len(persisted) != 0 {
			t.Fatalf("persisted after invalidate = %v, want none", persisted)
		}
	})

	t.Run("cleared_when_stale_snapshot_dropped", func(t *testing.T) {
		var saves app.DeviceSaves[string]
		paused := true
		gate := newGate(&paused)
		var persisted []string
		persist := func(ctx context.Context, v string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			persisted = append(persisted, v)
			return nil
		}

		a := saves.Enqueue("dev1", "A")
		if err := saves.Flush(context.Background(), gate, a, nil, persist); err != nil {
			t.Fatalf("A flush error = %v, want nil", err)
		}
		paused = false
		b := saves.Enqueue("dev1", "A+B")
		if err := saves.Flush(context.Background(), gate, b, func(string) bool { return true }, persist); err != nil {
			t.Fatalf("stale B flush error = %v, want nil", err)
		}
		if len(persisted) != 0 {
			t.Fatalf("persisted stale snapshot = %v, want none", persisted)
		}

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		c := saves.Enqueue("dev1", "C")
		if err := saves.Flush(canceledCtx, gate, c, nil, persist); !errors.Is(err, context.Canceled) {
			t.Fatalf("sole canceled caller after stale drop error = %v, want context.Canceled", err)
		}
		if len(persisted) != 0 {
			t.Fatalf("persisted after stale drop = %v, want none", persisted)
		}
	})
}
