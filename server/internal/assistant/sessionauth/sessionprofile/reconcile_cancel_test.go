package sessionprofile_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth/sessionprofile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestReconcileSingleflightLeaderCancelDoesNotDowngradeWaiter(t *testing.T) {
	// synctest lets the test prove the waiter has actually attached to the in-flight probe before the leader is
	// canceled: without it, the waiter can start after the probe is removed and launch a second one, which is the
	// scheduling window the old test accidentally accepted.
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		same := func(a, b string) bool { return a == b }
		routerSpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Route only.", false, false, false, "")
		if err != nil {
			t.Fatal(err)
		}

		st := &memProfileStore{}
		var book sessionprofile.Book
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		book.SetClock(func() time.Time { return now })
		book.SetReconcileTimeout(2 * time.Second)
		book.SetProbeBackoff(5 * time.Second)

		if err := book.Reserve(ctx, st, "box", "pre-1", "op-1", routerSpec); err != nil {
			t.Fatal(err)
		}

		probeEntered := make(chan struct{})
		releaseProbe := make(chan struct{})
		var enteredOnce sync.Once
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(releaseProbe) }) })
		var probeCalls atomic.Int32
		var probeCanceled atomic.Bool
		var probeMu sync.Mutex
		var probeMachine, probeOpID string

		query := func(qctx context.Context, machine, opID string) (proto.StartStatus, bool) {
			probeCalls.Add(1)
			probeMu.Lock()
			probeMachine, probeOpID = machine, opID
			probeMu.Unlock()
			enteredOnce.Do(func() { close(probeEntered) })
			select {
			case <-releaseProbe:
				return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID("rt-final")}, true
			case <-qctx.Done():
				probeCanceled.Store(true)
				return proto.StartStatus{}, false
			}
		}

		leaderCtx, cancelLeader := context.WithCancel(ctx)
		leaderDone := make(chan error, 1)
		go func() {
			_, _, lerr := book.Lookup(leaderCtx, st, "box", "ord-unrelated", same, query)
			leaderDone <- lerr
		}()

		<-probeEntered

		type waiterResult struct {
			binding sessionprofile.Binding
			ok      bool
			err     error
		}
		waiterDone := make(chan waiterResult, 1)
		go func() {
			b, ok, werr := book.Lookup(ctx, st, "box", "rt-final", same, query)
			waiterDone <- waiterResult{binding: b, ok: ok, err: werr}
		}()

		// Wait until every bubble goroutine is blocked: the waiter has reached the shared flight and is waiting on
		// its done channel, while the probe itself is still blocked on releaseProbe.
		synctest.Wait()
		if got := probeCalls.Load(); got != 1 {
			t.Fatalf("probeCalls after waiter attached = %d, want 1", got)
		}
		probeMu.Lock()
		gotMachine, gotOpID := probeMachine, probeOpID
		probeMu.Unlock()
		if gotMachine != "box" || gotOpID != "op-1" {
			t.Fatalf("shared probe key = (%q, %q), want (box, op-1) (machine and start op, not target session)", gotMachine, gotOpID)
		}

		// Cancel the leader while the waiter is attached to the same singleflight probe.
		cancelLeader()
		leaderErr := <-leaderDone
		if !errors.Is(leaderErr, context.Canceled) {
			t.Fatalf("canceled leader Lookup err = %v, want context.Canceled (fail-closed)", leaderErr)
		}
		select {
		case res := <-waiterDone:
			t.Fatalf("waiter returned before the shared probe finished: %+v", res)
		default:
		}

		releaseOnce.Do(func() { close(releaseProbe) })
		res := <-waiterDone
		if res.err != nil || !res.ok || !res.binding.Profile().IsRouter() || res.binding.SystemPrompt() != "Route only." {
			t.Fatalf("live waiter Lookup = (%+v, ok=%v, err=%v), want router binding", res.binding, res.ok, res.err)
		}
		if probeCanceled.Load() {
			t.Fatal("shared probe context was canceled by leader cancellation")
		}
		if got := probeCalls.Load(); got != 1 {
			t.Fatalf("probeCalls = %d, want 1", got)
		}

		// The recovered binding is durably committed by the surviving waiter, so a fresh Book reading the same
		// store resolves rt-final without another probe and without the canceled leader's process state.
		var reopened sessionprofile.Book
		reopened.SetClock(func() time.Time { return now })
		var reopenCalls atomic.Int32
		reopenQuery := func(context.Context, string, string) (proto.StartStatus, bool) {
			reopenCalls.Add(1)
			return proto.StartStatus{}, false
		}
		reopenedBinding, reopenedOK, err := reopened.Lookup(ctx, st, "box", "rt-final", same, reopenQuery)
		if err != nil || !reopenedOK || !reopenedBinding.Profile().IsRouter() || reopenedBinding.SystemPrompt() != "Route only." {
			t.Fatalf("reopened Book Lookup = (%+v, ok=%v, err=%v), want persisted router binding", reopenedBinding, reopenedOK, err)
		}
		if got := reopenCalls.Load(); got != 0 {
			t.Fatalf("reopened Book ran %d probes for a committed binding, want 0", got)
		}
	})
}

func TestReconcileShortDeadlineLeaderDoesNotTriggerBackoffOrDowngrade(t *testing.T) {
	ctx := t.Context()
	same := func(a, b string) bool { return a == b }
	routerSpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Route only.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	st := &memProfileStore{}
	var book sessionprofile.Book
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	book.SetClock(func() time.Time { return now })
	book.SetReconcileTimeout(2 * time.Second)
	book.SetProbeBackoff(30 * time.Second)

	if err := book.Reserve(ctx, st, "box", "pre-2", "op-2", routerSpec); err != nil {
		t.Fatal(err)
	}

	probeEntered := make(chan struct{})
	releaseProbe := make(chan struct{})
	probeFinished := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseProbe) }) })
	var callNum atomic.Int32

	// First call returns StartStatusStarting (not yet bound), second returns Started.
	// If the short-deadline leader poisoned probeBackoffUntil, the immediate follow-up
	// live caller at the same clock `now` would be suppressed and silently downgrade rt-final-2.
	query := func(qctx context.Context, machine, opID string) (proto.StartStatus, bool) {
		n := callNum.Add(1)
		if n == 1 {
			close(probeEntered)
			defer close(probeFinished)
			select {
			case <-releaseProbe:
				return proto.StartStatus{State: proto.StartStatusPending}, true
			case <-qctx.Done():
				return proto.StartStatus{}, false
			}
		}
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID("rt-final-2")}, true
	}

	shortCtx, cancelShort := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancelShort()
	leaderDone := make(chan error, 1)
	go func() {
		_, _, lerr := book.Lookup(shortCtx, st, "box", "rt-final-2", same, query)
		leaderDone <- lerr
	}()

	<-probeEntered
	leaderErr := <-leaderDone
	if !errors.Is(leaderErr, context.DeadlineExceeded) {
		t.Errorf("short-deadline leader Lookup err = %v, want context.DeadlineExceeded", leaderErr)
	}

	releaseOnce.Do(func() { close(releaseProbe) })
	<-probeFinished

	// Immediate live caller at the exact same clock instant must NOT be suppressed by backoff.
	if err := book.CheckRoleChange(ctx, st, "rt-final-2", "main", query); !errors.Is(err, sessionprofile.ErrRouterRoleConflict) {
		t.Fatalf("CheckRoleChange after leader deadline = %v, want ErrRouterRoleConflict", err)
	}
	params := map[string]any{"text": "hello"}
	if err := book.ApplySendParams(ctx, st, "box", "rt-final-2", params, true, same, query); err != nil {
		t.Fatalf("ApplySendParams = %v", err)
	}
	if params[assistantwire.SessionProfileParam] != string(assistantwire.SessionProfileRouter) {
		t.Fatalf("ApplySendParams profile = %v, want router", params[assistantwire.SessionProfileParam])
	}
}

func TestReconcileCancellationFailClosedProperty(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	routerSpec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Route only.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		st := &memProfileStore{}
		var book sessionprofile.Book
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		book.SetClock(func() time.Time { return now })
		book.SetReconcileTimeout(2 * time.Second)
		book.SetProbeBackoff(30 * time.Second)

		opCount := rapid.IntRange(1, 3).Draw(rt, "opCount")
		targetOp := rapid.IntRange(0, opCount-1).Draw(rt, "targetOp")
		preCanceled := rapid.Bool().Draw(rt, "preCanceled")
		entry := rapid.IntRange(0, 3).Draw(rt, "entry")
		withWaiter := rapid.Bool().Draw(rt, "withWaiter")

		for i := range opCount {
			opID := fmt.Sprintf("op-%d", i)
			preID := fmt.Sprintf("pre-%d", i)
			if err := book.Reserve(ctx, st, "box", preID, opID, routerSpec); err != nil {
				rt.Fatal(err)
			}
		}

		targetOpID := fmt.Sprintf("op-%d", targetOp)
		finalSID := "rt-final-prop"

		if preCanceled {
			cctx, cancel := context.WithCancel(ctx)
			cancel()
			var calls atomic.Int32
			query := func(_ context.Context, _, opID string) (proto.StartStatus, bool) {
				calls.Add(1)
				if opID == targetOpID {
					return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(finalSID)}, true
				}
				return proto.StartStatus{State: proto.StartStatusUnknown}, true
			}
			var callErr error
			switch entry {
			case 0:
				_, _, callErr = book.Lookup(cctx, st, "box", finalSID, same, query)
			case 1:
				_, callErr = book.IsRouterSession(cctx, st, finalSID, query)
			case 2:
				callErr = book.CheckRoleChange(cctx, st, finalSID, "main", query)
			case 3:
				callErr = book.ApplySendParams(cctx, st, "box", finalSID, map[string]any{}, true, same, query)
			}
			if !errors.Is(callErr, context.Canceled) {
				rt.Fatalf("pre-canceled entry %d err = %v, want context.Canceled", entry, callErr)
			}
			if calls.Load() != 0 {
				rt.Fatalf("pre-canceled caller executed %d probes, want 0", calls.Load())
			}
			// Subsequent live call must still reconcile immediately without backoff.
			got, ok, err := book.Lookup(ctx, st, "box", finalSID, same, query)
			if err != nil || !ok || !got.Profile().IsRouter() {
				rt.Fatalf("live Lookup after pre-canceled caller = (%+v, %v, %v)", got, ok, err)
			}
			return
		}

		entered := make(chan struct{}, opCount)
		release := make(chan struct{})
		var probeDone sync.WaitGroup
		var enteredOps sync.Map
		query := func(qctx context.Context, _, opID string) (proto.StartStatus, bool) {
			if _, loaded := enteredOps.LoadOrStore(opID, struct{}{}); !loaded {
				probeDone.Add(1)
				defer probeDone.Done()
				entered <- struct{}{}
				select {
				case <-release:
				case <-qctx.Done():
					return proto.StartStatus{}, false
				}
			}
			if opID == targetOpID {
				return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(finalSID)}, true
			}
			return proto.StartStatus{State: proto.StartStatusUnknown}, true
		}

		leaderCtx, cancelLeader := context.WithCancel(ctx)
		leaderDone := make(chan error, 1)
		go func() {
			var err error
			switch entry {
			case 0:
				_, _, err = book.Lookup(leaderCtx, st, "box", finalSID, same, query)
			case 1:
				_, err = book.IsRouterSession(leaderCtx, st, finalSID, query)
			case 2:
				err = book.CheckRoleChange(leaderCtx, st, finalSID, "main", query)
			case 3:
				err = book.ApplySendParams(leaderCtx, st, "box", finalSID, map[string]any{}, true, same, query)
			}
			leaderDone <- err
		}()

		for range opCount {
			<-entered
		}
		var waiterDone chan error
		if withWaiter {
			waiterDone = make(chan error, 1)
			go func() {
				waiterDone <- book.CheckRoleChange(ctx, st, finalSID, "main", query)
			}()
		}

		cancelLeader()
		if err := <-leaderDone; !errors.Is(err, context.Canceled) {
			close(release)
			probeDone.Wait()
			rt.Fatalf("canceled leader entry %d err = %v, want context.Canceled", entry, err)
		}
		close(release)
		if waiterDone != nil {
			if err := <-waiterDone; !errors.Is(err, sessionprofile.ErrRouterRoleConflict) {
				probeDone.Wait()
				rt.Fatalf("concurrent live waiter CheckRoleChange err = %v, want ErrRouterRoleConflict", err)
			}
		}
		probeDone.Wait()
		// Even without a concurrent waiter, a follow-up live call must reconcile cleanly without backoff.
		if err := book.CheckRoleChange(ctx, st, finalSID, "main", query); !errors.Is(err, sessionprofile.ErrRouterRoleConflict) {
			rt.Fatalf("post-cancel live CheckRoleChange err = %v, want ErrRouterRoleConflict", err)
		}
	})
}
