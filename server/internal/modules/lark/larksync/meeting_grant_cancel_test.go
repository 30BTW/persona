package larksync

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larksyncwire"
	"pgregory.net/rapid"
)

type gatedDevicePollAuth struct {
	*countingUserAuth
	pollEntered chan struct{}
	pollRelease chan struct{}
	onceEntered sync.Once
	result      larksyncwire.DevicePoll
}

func (g *gatedDevicePollAuth) DevicePoll(ctx context.Context, app larksyncwire.App, deviceCode string) (larksyncwire.DevicePoll, error) {
	if g.polls != nil {
		g.polls.Add(1)
	}
	g.onceEntered.Do(func() {
		if g.pollEntered != nil {
			close(g.pollEntered)
		}
	})
	if g.pollRelease != nil {
		select {
		case <-g.pollRelease:
		case <-ctx.Done():
			return larksyncwire.DevicePoll{}, ctx.Err()
		}
	}
	return g.result, nil
}

func TestPollOwnerSkipsCanceledWaiterBeforeAfterFuncRuns(t *testing.T) {
	w, begun, scopes, polls := newOwnerWorld(t)
	auth := &gatedDevicePollAuth{
		countingUserAuth: &countingUserAuth{fakeUserAuth: w.ua, begun: begun, scopes: scopes, polls: polls},
		pollEntered:      make(chan struct{}),
		pollRelease:      make(chan struct{}),
		result: larksyncwire.DevicePoll{
			Status: larksyncwire.DeviceDone,
			Token: larksyncwire.Token{
				AccessToken:  "acc-meet",
				RefreshToken: "ref-meet",
				ExpiresAt:    w.now().Add(2 * time.Hour),
				OpenID:       "ou_owner",
				TenantKey:    "t1",
				Name:         "Owner",
				Scopes:       []string{MeetingScope, scopeOffline},
			},
		},
	}
	w.svc.userAuth = auth

	liveNotified := make(chan struct{}, 2)
	var canceledNotified atomic.Int32

	liveCtx, cancelLive := context.WithCancel(t.Context())
	defer cancelLive()
	if _, err := w.svc.AskOwner(liveCtx, "ou_owner", [][]string{{MeetingScope}}, func() {
		liveNotified <- struct{}{}
	}); err != nil {
		t.Fatalf("first AskOwner: %v", err)
	}
	<-auth.pollEntered

	canceledCtx, cancelSecond := context.WithCancel(t.Context())
	// Cancel the second waiter after it joins a.waiters but before watchOwnerWaiter installs AfterFunc,
	// then let pollOwner complete immediately.
	w.svc.ownerJoined = func() {
		cancelSecond()
		close(auth.pollRelease)
		waitFor(t, "pollOwner to finish", func() bool {
			w.svc.ownerMu.Lock()
			defer w.svc.ownerMu.Unlock()
			return w.svc.ownerAsk == nil
		})
	}
	if _, err := w.svc.AskOwner(canceledCtx, "ou_owner", [][]string{{MeetingScope}}, func() {
		canceledNotified.Add(1)
	}); err != nil {
		t.Fatalf("second AskOwner: %v", err)
	}

	select {
	case <-liveNotified:
	case <-time.After(5 * time.Second):
		t.Fatal("live waiter was not notified")
	}
	// Yield to give any erroneously launched callback goroutine a chance to run.
	for range 8 {
		runtime.Gosched()
	}
	if n := canceledNotified.Load(); n != 0 {
		t.Fatalf("canceled waiter callback ran %d time(s), want 0", n)
	}
}

func TestAskOwnerAndAwaitOwnerRejectPreCanceledContext(t *testing.T) {
	t.Run("AskOwner_pre_canceled_does_not_begin_device_flow", func(t *testing.T) {
		w, begun, _, _ := newOwnerWorld(t)
		w.svc.ownerPoll = time.Hour

		canceled, cancel := context.WithCancel(t.Context())
		cancel()

		var notified atomic.Int32
		link, err := w.svc.AskOwner(canceled, "ou_owner", [][]string{{MeetingScope}}, func() {
			notified.Add(1)
		})
		if !errors.Is(err, context.Canceled) || link != "" {
			t.Fatalf("AskOwner(canceled) = (%q, %v), want (\"\", context.Canceled)", link, err)
		}
		if n := begun.Load(); n != 0 {
			t.Fatalf("DeviceBegin called %d time(s) for pre-canceled ctx, want 0", n)
		}
		w.svc.ownerMu.Lock()
		ask := w.svc.ownerAsk
		w.svc.ownerMu.Unlock()
		if ask != nil {
			t.Fatal("pre-canceled AskOwner left ownerAsk running")
		}
	})

	t.Run("AwaitOwner_pre_canceled_does_not_restart_polling", func(t *testing.T) {
		w, _, _, _ := newOwnerWorld(t)
		w.svc.ownerPoll = time.Hour

		firstCtx, stopFirst := context.WithCancel(t.Context())
		if _, err := w.svc.AskOwner(firstCtx, "ou_owner", [][]string{{MeetingScope}}, nil); err != nil {
			t.Fatalf("seed AskOwner: %v", err)
		}
		stopFirst()
		waitFor(t, "first poller to stop", func() bool {
			w.svc.ownerMu.Lock()
			defer w.svc.ownerMu.Unlock()
			return w.svc.ownerAsk == nil
		})

		restarted := NewService(w.host)
		restarted.userAuth, restarted.now, restarted.ownerPoll = w.svc.userAuth, w.now, 5*time.Millisecond

		canceled, cancel := context.WithCancel(t.Context())
		cancel()

		if ok := restarted.AwaitOwner(canceled, "ou_owner", func() {}); ok {
			t.Fatal("AwaitOwner(canceled) returned true, want false")
		}
		restarted.ownerMu.Lock()
		ask := restarted.ownerAsk
		restarted.ownerMu.Unlock()
		if ask != nil {
			t.Fatal("pre-canceled AwaitOwner started polling from persisted ask")
		}
	})
}

func TestRapidOwnerGrantCanceledWaitersNeverNotified(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		w, begun, scopes, polls := newOwnerWorld(t)
		auth := &gatedDevicePollAuth{
			countingUserAuth: &countingUserAuth{fakeUserAuth: w.ua, begun: begun, scopes: scopes, polls: polls},
			pollEntered:      make(chan struct{}),
			pollRelease:      make(chan struct{}),
			result: larksyncwire.DevicePoll{
				Status: larksyncwire.DeviceDone,
				Token: larksyncwire.Token{
					AccessToken:  "acc-rapid",
					RefreshToken: "ref-rapid",
					ExpiresAt:    w.now().Add(2 * time.Hour),
					OpenID:       "ou_owner",
					TenantKey:    "t1",
					Name:         "Owner",
					Scopes:       []string{MeetingScope, scopeOffline},
				},
			},
		}
		w.svc.userAuth = auth

		nWaiters := rapid.IntRange(2, 6).Draw(rt, "nWaiters")
		// Waiter 0 stays live so the ask always completes and reaches DeviceDone.
		liveCount := 1
		liveCh := make(chan struct{}, nWaiters)
		var canceledDone atomic.Int32

		liveCtx, cancelLive := context.WithCancel(context.Background())
		defer cancelLive()
		if _, err := w.svc.AskOwner(liveCtx, "ou_owner", [][]string{{MeetingScope}}, func() {
			liveCh <- struct{}{}
		}); err != nil {
			rt.Fatalf("waiter 0 AskOwner: %v", err)
		}
		<-auth.pollEntered

		var cancels []context.CancelFunc
		defer func() {
			for _, c := range cancels {
				c()
			}
		}()

		for i := 1; i < nWaiters; i++ {
			mode := rapid.IntRange(0, 2).Draw(rt, "mode")
			cctx, cancel := context.WithCancel(context.Background())
			cancels = append(cancels, cancel)
			switch mode {
			case 0: // live waiter
				liveCount++
				w.svc.ownerJoined = nil
				if _, err := w.svc.AskOwner(cctx, "ou_owner", [][]string{{MeetingScope}}, func() {
					liveCh <- struct{}{}
				}); err != nil {
					rt.Fatalf("live waiter %d: %v", i, err)
				}
			case 1: // pre-canceled waiter
				cancel()
				w.svc.ownerJoined = nil
				if _, err := w.svc.AskOwner(cctx, "ou_owner", [][]string{{MeetingScope}}, func() {
					canceledDone.Add(1)
				}); !errors.Is(err, context.Canceled) {
					rt.Fatalf("pre-canceled waiter %d: err=%v, want context.Canceled", i, err)
				}
			case 2: // canceled right after joining before watchOwnerWaiter runs
				w.svc.ownerJoined = func() { cancel() }
				if _, err := w.svc.AskOwner(cctx, "ou_owner", [][]string{{MeetingScope}}, func() {
					canceledDone.Add(1)
				}); err != nil {
					rt.Fatalf("mid-cancel waiter %d: %v", i, err)
				}
				w.svc.ownerJoined = nil
			}
		}

		close(auth.pollRelease)
		timeout := time.NewTimer(3 * time.Second)
		defer timeout.Stop()
		for i := range liveCount {
			select {
			case <-liveCh:
			case <-timeout.C:
				rt.Fatalf("live notifications = %d, want %d", i, liveCount)
			}
		}
		for range 8 {
			runtime.Gosched()
		}
		if got := canceledDone.Load(); got != 0 {
			rt.Fatalf("canceled waiter notifications = %d, want 0", got)
		}
	})
}
