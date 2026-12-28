package devices

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestRelayInvokeCapsLongerParentDeadlineToCallTimeout reproduces the
// production hang where a caller RPC context carries a deadline longer than
// t.callTimeout (e.g. 5m outer deadline vs 20s callTimeout): previously invoke
// skipped context.WithTimeout whenever ctx already had any deadline, leaving
// the call hung until the outer deadline instead of timing out and cancelling
// the relay call at callTimeout.
func TestRelayInvokeCapsLongerParentDeadlineToCallTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &fakeRelayHub{
			handle: func(ctx context.Context, _ wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
				<-ctx.Done()
				return wire.DeviceRelayCallResult{}, ctx.Err()
			},
		}
		transport := NewRelayTransport(hub)
		transport.callTimeout = 20 * time.Second

		parentCtx, cancelParent := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancelParent()

		start := time.Now()
		_, err := transport.ReadRecords(parentCtx, Query{DeviceID: "phone-a"})
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ReadRecords err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed != 20*time.Second {
			t.Fatalf("elapsed = %v, want 20s (callTimeout ignored under longer parent deadline)", elapsed)
		}
		if parentCtx.Err() != nil {
			t.Fatalf("parentCtx unexpectedly expired before callTimeout: %v", parentCtx.Err())
		}
		hub.mu.Lock()
		cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
		hub.mu.Unlock()
		if len(cancels) != 1 || cancels[0].Reason != "timeout" {
			t.Fatalf("cancels = %+v, want 1 cancel with reason timeout", cancels)
		}
	})
}

// TestRelayInvokeSkipsDispatchWhenContextAlreadyDone verifies that an already
// canceled or expired caller context returns ctx.Err() immediately without
// spawning DeviceRelayCall or firing a spurious DeviceRelayCancel RPC.
func TestRelayInvokeSkipsDispatchWhenContextAlreadyDone(t *testing.T) {
	cases := []struct {
		name string
		make func() (context.Context, context.CancelFunc)
		want error
	}{
		{
			name: "already_canceled",
			make: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			want: context.Canceled,
		},
		{
			name: "already_expired",
			make: func() (context.Context, context.CancelFunc) {
				return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			},
			want: context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := &fakeRelayHub{
				handle: func(ctx context.Context, _ wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
					return wire.DeviceRelayCallResult{}, ctx.Err()
				},
			}
			transport := NewRelayTransport(hub)
			ctx, cancel := tc.make()
			defer cancel()

			_, err := transport.ReadRecords(ctx, Query{DeviceID: "phone-a"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := hub.callCount(); got != 0 {
				t.Fatalf("DeviceRelayCall count = %d, want 0 for already-done context", got)
			}
			hub.mu.Lock()
			cancelCount := len(hub.cancels)
			hub.mu.Unlock()
			if cancelCount != 0 {
				t.Fatalf("DeviceRelayCancel count = %d, want 0 for never-dispatched call", cancelCount)
			}
		})
	}
}

// TestRelayInvokeEffectiveDeadlineProperty checks across randomized
// (callTimeout, parentTimeout) pairs under synctest that invoke always times
// out at min(callTimeout, parentTimeout), sends matching TimeoutMs, and fires
// exactly one DeviceRelayCancel with reason "timeout".
func TestRelayInvokeEffectiveDeadlineProperty(t *testing.T) {
	const seeds = 20
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a5))
		callSec := time.Duration(1+rng.IntN(30)) * time.Second
		parentSec := time.Duration(1+rng.IntN(60)) * time.Second
		wantDuration := min(callSec, parentSec)

		synctest.Test(t, func(t *testing.T) {
			var seenTimeoutMS atomic.Int64
			hub := &fakeRelayHub{
				handle: func(ctx context.Context, p wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
					seenTimeoutMS.Store(int64(p.TimeoutMs))
					<-ctx.Done()
					return wire.DeviceRelayCallResult{}, ctx.Err()
				},
			}
			transport := NewRelayTransport(hub)
			transport.callTimeout = callSec

			parentCtx, cancel := context.WithTimeout(context.Background(), parentSec)
			defer cancel()

			start := time.Now()
			_, err := transport.ReadRecords(parentCtx, Query{DeviceID: "phone-a"})
			elapsed := time.Since(start)
			synctest.Wait()

			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("seed %d: err = %v, want DeadlineExceeded", seed, err)
			}
			if elapsed != wantDuration {
				t.Fatalf("seed %d: elapsed = %v, want min(call=%v, parent=%v) = %v",
					seed, elapsed, callSec, parentSec, wantDuration)
			}
			wantMS := int64(wantDuration / time.Millisecond)
			if got := seenTimeoutMS.Load(); got != wantMS {
				t.Fatalf("seed %d: TimeoutMs = %d, want %d", seed, got, wantMS)
			}
			hub.mu.Lock()
			cancels := append([]wire.DeviceRelayCancelParams(nil), hub.cancels...)
			hub.mu.Unlock()
			if len(cancels) != 1 || cancels[0].Reason != "timeout" {
				t.Fatalf("seed %d: cancels = %+v, want 1 timeout cancel", seed, cancels)
			}
		})
	}
}
