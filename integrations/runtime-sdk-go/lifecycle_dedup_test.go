package runtimesdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type triggerDeadlineCtx struct {
	done chan struct{}
	once sync.Once
}

func newTriggerDeadlineCtx() *triggerDeadlineCtx {
	return &triggerDeadlineCtx{done: make(chan struct{})}
}

func (c *triggerDeadlineCtx) expire() {
	c.once.Do(func() { close(c.done) })
}

func (c *triggerDeadlineCtx) Deadline() (time.Time, bool) { return time.Time{}, true }
func (c *triggerDeadlineCtx) Done() <-chan struct{}       { return c.done }
func (c *triggerDeadlineCtx) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (c *triggerDeadlineCtx) Value(any) any { return nil }

func TestClientStartContextCancelClosesClientAndUnblocksWaitReady(t *testing.T) {
	t.Run("cancel_before_ready_unblocks_waitready", func(t *testing.T) {
		dialEntered := make(chan struct{})
		var dialOnce sync.Once

		client, err := NewClient(Config{
			Runtime: "cancel-before-ready",
			Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				dialOnce.Do(func() { close(dialEntered) })
				<-ctx.Done()
				return nil, ctx.Err()
			},
			BaseRetry: 10 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })

		startCtx, cancelStart := context.WithCancel(context.Background())
		if err := client.Start(startCtx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		select {
		case <-dialEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("dial did not start")
		}

		waitErrCh := make(chan error, 1)
		waitCtx, cancelWait := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelWait()
		go func() {
			_, err := client.WaitReady(waitCtx)
			waitErrCh <- err
		}()

		cancelStart()

		select {
		case err := <-waitErrCh:
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("WaitReady after Start(ctx) cancel = %v, want ErrClosed", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("WaitReady hung after Start(ctx) was canceled")
		}

		if err := client.Call(context.Background(), "echo.ping", nil, nil); !errors.Is(err, ErrClosed) {
			t.Fatalf("Call after Start(ctx) cancel = %v, want ErrClosed", err)
		}
		if err := client.Notify("runtime.ping", nil); !errors.Is(err, ErrClosed) {
			t.Fatalf("Notify after Start(ctx) cancel = %v, want ErrClosed", err)
		}
		if err := client.Start(context.Background()); !errors.Is(err, ErrClosed) {
			t.Fatalf("second Start after Start(ctx) cancel = %v, want ErrClosed", err)
		}
		if err := client.Close(); err != nil {
			t.Fatalf("Close after Start(ctx) cancel: %v", err)
		}
	})

	t.Run("cancel_after_ready_closes_client", func(t *testing.T) {
		node := startFakeNode(t, fakeNodeOptions{})
		client, err := NewClient(Config{
			Runtime:    "cancel-after-ready",
			SocketPath: node.socketPath,
			BaseRetry:  10 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })

		startCtx, cancelStart := context.WithCancel(context.Background())
		if err := client.Start(startCtx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if _, err := client.WaitReady(testCtx(t)); err != nil {
			t.Fatalf("WaitReady: %v", err)
		}

		cancelStart()

		waitCtx, cancelWait := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancelWait()
		for {
			_, err := client.WaitReady(waitCtx)
			if errors.Is(err, ErrClosed) {
				break
			}
			if waitCtx.Err() != nil {
				t.Fatalf("Client never transitioned to ErrClosed after Start(ctx) cancel (last err=%v)", err)
			}
		}

		if err := client.Call(context.Background(), "echo.ping", nil, nil); !errors.Is(err, ErrClosed) {
			t.Fatalf("Call after Start(ctx) cancel = %v, want ErrClosed", err)
		}
	})

	t.Run("cancel_during_blocked_handshake_write_unblocks_waitready", func(t *testing.T) {
		dialed := make(chan struct{})
		var dialOnce sync.Once
		var serverEnd net.Conn
		t.Cleanup(func() {
			if serverEnd != nil {
				_ = serverEnd.Close()
			}
		})

		client, err := NewClient(Config{
			Runtime:      "cancel-blocked-handshake-write",
			HelloTimeout: 5 * time.Second,
			Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				cConn, sConn := net.Pipe()
				// Server intentionally never reads sConn, blocking client's synchronous hello Write.
				serverEnd = sConn
				dialOnce.Do(func() { close(dialed) })
				return cConn, nil
			},
			BaseRetry: 10 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })

		startCtx, cancelStart := context.WithCancel(context.Background())
		if err := client.Start(startCtx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		select {
		case <-dialed:
		case <-time.After(2 * time.Second):
			t.Fatal("dial did not complete")
		}

		waitErrCh := make(chan error, 1)
		waitCtx, cancelWait := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelWait()
		go func() {
			_, err := client.WaitReady(waitCtx)
			waitErrCh <- err
		}()

		// Cancel Start(ctx) while runtime.hello Write is blocked on the non-reading net.Pipe.
		cancelStart()

		select {
		case err := <-waitErrCh:
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("WaitReady after cancel during blocked handshake write = %v, want ErrClosed", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("WaitReady hung when Start(ctx) was canceled during blocked handshake write")
		}
	})

	t.Run("cancel_during_blocked_handshake_cancel_notify_unblocks_waitready", func(t *testing.T) {
		helloRead := make(chan struct{})
		var serverEnd net.Conn
		t.Cleanup(func() {
			if serverEnd != nil {
				_ = serverEnd.Close()
			}
		})

		client, err := NewClient(Config{
			Runtime:      "cancel-blocked-rpc-cancel-write",
			HelloTimeout: 5 * time.Second,
			Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				cConn, sConn := net.Pipe()
				serverEnd = sConn
				go func() {
					// Read the runtime.hello frame, then stop reading so any rpc.cancel write blocks.
					r := bufio.NewReader(sConn)
					if _, rErr := r.ReadBytes('\n'); rErr == nil {
						close(helloRead)
					}
				}()
				return cConn, nil
			},
			BaseRetry: 10 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })

		startCtx, cancelStart := context.WithCancel(context.Background())
		if err := client.Start(startCtx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		select {
		case <-helloRead:
		case <-time.After(2 * time.Second):
			t.Fatal("server never received runtime.hello frame")
		}

		waitErrCh := make(chan error, 1)
		waitCtx, cancelWait := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelWait()
		go func() {
			_, err := client.WaitReady(waitCtx)
			waitErrCh <- err
		}()

		cancelStart()

		select {
		case err := <-waitErrCh:
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("WaitReady after cancel during blocked rpc.cancel write = %v, want ErrClosed", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("WaitReady hung when Start(ctx) was canceled while rpc.cancel write would block")
		}
	})

	t.Run("hello_timeout_during_blocked_handshake_write_recovers", func(t *testing.T) {
		node := startFakeNode(t, fakeNodeOptions{})
		var dialCount atomic.Int32
		var stalePipe net.Conn
		t.Cleanup(func() {
			if stalePipe != nil {
				_ = stalePipe.Close()
			}
		})

		client, err := NewClient(Config{
			Runtime:      "hello-timeout-blocked-write",
			HelloTimeout: 50 * time.Millisecond,
			BaseRetry:    10 * time.Millisecond,
			Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				if dialCount.Add(1) == 1 {
					cConn, sConn := net.Pipe()
					stalePipe = sConn
					return cConn, nil
				}
				return dialDefault(ctx, node.socketPath)
			},
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })

		ctx := testCtx(t)
		if err := client.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if _, err := client.WaitReady(ctx); err != nil {
			t.Fatalf("WaitReady did not recover after blocked first handshake timed out: %v", err)
		}
		if got := dialCount.Load(); got < 2 {
			t.Fatalf("expected reconnect after first blocked handshake timed out, dialCount=%d", got)
		}
	})
}

func TestClientCloseFromOnEventDoesNotDeadlockAndStopsBufferedFrames(t *testing.T) {
	ctx := testCtx(t)
	closeErrCh := make(chan error, 1)
	var event2Seen atomic.Bool
	var dialed atomic.Bool

	var client *Client
	var err error
	client, err = NewClient(Config{
		Runtime: "close-from-onevent",
		Dial: func(dialCtx context.Context, _ string) (net.Conn, error) {
			if !dialed.CompareAndSwap(false, true) {
				<-dialCtx.Done()
				return nil, dialCtx.Err()
			}
			cConn, sConn := net.Pipe()
			go func() {
				defer sConn.Close()
				r := bufio.NewReader(sConn)
				line, err := r.ReadBytes('\n')
				if err != nil {
					return
				}
				var req wireFrame
				if err := json.Unmarshal(line, &req); err != nil {
					return
				}
				helloReply := fmt.Sprintf(
					`{"id":%q,"result":{"protocol":1,"hub":true,"features":["prefer_running"]}}`+"\n",
					req.ID,
				)
				if _, err := sConn.Write([]byte(helloReply)); err != nil {
					return
				}
				// Send two notifications in one write so bufio.Reader buffers both together.
				burst := `{"event":"custom.one","params":{}}` + "\n" +
					`{"event":"custom.two","params":{}}` + "\n"
				if _, err := sConn.Write([]byte(burst)); err != nil {
					return
				}
				_, _ = r.ReadByte()
			}()
			return cConn, nil
		},
		OnEvent: func(event string, _ json.RawMessage) {
			switch event {
			case "custom.one":
				closeErrCh <- client.Close()
			case "custom.two":
				event2Seen.Store(true)
			}
		},
		BaseRetry: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	select {
	case err := <-closeErrCh:
		if err != nil {
			t.Fatalf("Client.Close() inside OnEvent returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Client.Close() inside OnEvent deadlocked")
	}

	if event2Seen.Load() {
		t.Fatal("buffered frame custom.two was dispatched after Close() inside OnEvent")
	}
}

func TestPeerCloseStopsBufferedFrames(t *testing.T) {
	c1, c2 := net.Pipe()
	t.Cleanup(func() {
		_ = c1.Close()
		_ = c2.Close()
	})

	event1Entered := make(chan struct{})
	releaseEvent1 := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseEvent1) }) }
	t.Cleanup(release)

	var event2Seen atomic.Bool
	event1Done := make(chan struct{})

	p := newPeer(c1, "g", 0, nil, func(event string, _ json.RawMessage) {
		switch event {
		case "ev.one":
			close(event1Entered)
			<-releaseEvent1
			close(event1Done)
		case "ev.two":
			event2Seen.Store(true)
		}
	})
	p.start()

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_, _ = c2.Write([]byte(`{"event":"ev.one","params":{}}` + "\n" + `{"event":"ev.two","params":{}}` + "\n"))
	}()

	select {
	case <-event1Entered:
	case <-time.After(2 * time.Second):
		t.Fatal("ev.one did not start")
	}
	select {
	case <-writeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("combined write did not finish")
	}

	p.close(ErrClosed)
	release()

	select {
	case <-event1Done:
	case <-time.After(2 * time.Second):
		t.Fatal("ev.one did not finish")
	}
	p.waitHandlers()

	if event2Seen.Load() {
		t.Fatal("buffered ev.two was dispatched after peer.close()")
	}
}

func TestSendDedupSettlementRefreshesTTLAndTimeoutLeaderRetriesWaiters(t *testing.T) {
	t.Run("long_running_send_ttl_starts_at_settlement", func(t *testing.T) {
		cur := time.Unix(1_700_000_000, 0)
		d := newSendDedup(time.Minute, 10, func() time.Time { return cur })

		var calls int
		res, err := d.do(context.Background(), "m-slow", false, func(context.Context) (SendResult, error) {
			calls++
			cur = cur.Add(90 * time.Second)
			return SendResult{OK: true}, nil
		})
		if err != nil || !res.OK || calls != 1 {
			t.Fatalf("first slow send: res=%+v err=%v calls=%d", res, err, calls)
		}

		cur = cur.Add(30 * time.Second)
		res, err = d.do(context.Background(), "m-slow", false, func(context.Context) (SendResult, error) {
			calls++
			return SendResult{OK: true, Queued: true}, nil
		})
		if err != nil || !res.OK || res.Queued || calls != 1 {
			t.Fatalf("retry within post-settlement TTL re-executed: res=%+v err=%v calls=%d, want Queued=false calls=1", res, err, calls)
		}

		cur = cur.Add(31 * time.Second)
		res, err = d.do(context.Background(), "m-slow", false, func(context.Context) (SendResult, error) {
			calls++
			return SendResult{OK: true, Queued: true}, nil
		})
		if err != nil || !res.OK || !res.Queued || calls != 2 {
			t.Fatalf("retry after post-settlement TTL: res=%+v err=%v calls=%d, want Queued=true calls=2", res, err, calls)
		}
	})

	t.Run("long_running_unknown_error_ttl_starts_at_settlement", func(t *testing.T) {
		cur := time.Unix(1_700_000_000, 0)
		d := newSendDedup(time.Minute, 10, func() time.Time { return cur })
		unknownData, _ := json.Marshal(SendErrorData{Delivered: "unknown"})
		unknownErr := NewRPCError(ErrCodeInternal, "delivery unknown", unknownData)

		var calls int
		_, err := d.do(context.Background(), "m-slow-unknown", false, func(context.Context) (SendResult, error) {
			calls++
			cur = cur.Add(90 * time.Second)
			return SendResult{}, unknownErr
		})
		if !isDeliveredUnknown(err) || calls != 1 {
			t.Fatalf("first slow unknown send: err=%v calls=%d", err, calls)
		}

		cur = cur.Add(30 * time.Second)
		_, err = d.do(context.Background(), "m-slow-unknown", false, func(context.Context) (SendResult, error) {
			calls++
			return SendResult{OK: true}, nil
		})
		if !isDeliveredUnknown(err) || calls != 1 {
			t.Fatalf("retry after slow unknown re-executed: err=%v calls=%d, want delivered=unknown calls=1", err, calls)
		}
	})

	t.Run("timed_out_leader_returning_ErrTimeout_lets_live_waiter_retry", func(t *testing.T) {
		d := newSendDedup(time.Minute, 10, time.Now)

		leaderCtx := newTriggerDeadlineCtx()
		t.Cleanup(leaderCtx.expire)
		leaderStarted := make(chan struct{})
		waiterBlocked := make(chan struct{})

		var calls atomic.Int32
		leaderDone := make(chan error, 1)
		go func() {
			_, err := d.do(leaderCtx, "m-timeout", false, func(ctx context.Context) (SendResult, error) {
				calls.Add(1)
				close(leaderStarted)
				<-ctx.Done()
				return SendResult{}, NewRPCError(ErrCodeTimeout, "upstream timed out", nil)
			})
			leaderDone <- err
		}()
		select {
		case <-leaderStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("leader did not start")
		}

		waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelWaiter()
		obsCtx := &observeDoneCtx{
			Context: waiterCtx,
			onDone:  func() { close(waiterBlocked) },
		}

		type outcome struct {
			res SendResult
			err error
		}
		waiterDone := make(chan outcome, 1)
		go func() {
			res, err := d.do(obsCtx, "m-timeout", false, func(ctx context.Context) (SendResult, error) {
				calls.Add(1)
				return SendResult{OK: true}, nil
			})
			waiterDone <- outcome{res: res, err: err}
		}()

		select {
		case <-waiterBlocked:
		case <-time.After(2 * time.Second):
			t.Fatal("waiter did not block on in-flight leader")
		}
		leaderCtx.expire()

		select {
		case err := <-leaderDone:
			if !errors.Is(err, ErrTimeout) {
				t.Fatalf("leader err = %v, want ErrTimeout", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("leader did not finish")
		}

		select {
		case out := <-waiterDone:
			if out.err != nil || !out.res.OK {
				t.Fatalf("live waiter after timed-out leader: res=%+v err=%v, want OK=true nil", out.res, out.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiter did not finish")
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("handler calls = %d, want 2", got)
		}
	})
}

func TestEventDedupMarkRefreshesEvictionOrder(t *testing.T) {
	cur := time.Unix(1_700_000_000, 0)
	d := newEventDedup(10*time.Minute, 2, func() time.Time { return cur })

	d.mark("a")
	cur = cur.Add(time.Second)
	d.mark("b")
	cur = cur.Add(time.Second)
	d.mark("a")
	cur = cur.Add(time.Second)
	d.mark("c")

	if d.seen("b") {
		t.Fatal("oldest entry b should have been evicted")
	}
	if !d.seen("a") {
		t.Fatal("refreshed entry a was evicted ahead of older entry b")
	}
	if !d.seen("c") {
		t.Fatal("newest entry c should remain")
	}
}

func TestEventDedupStateMachineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ttlSec := rapid.IntRange(1, 6).Draw(rt, "ttlSec")
		maxEntries := rapid.IntRange(1, 5).Draw(rt, "maxEntries")
		ttl := time.Duration(ttlSec) * time.Second
		cur := time.Unix(1_700_000_000, 0)
		d := newEventDedup(ttl, maxEntries, func() time.Time { return cur })

		// Independent reference model tracking settled entries and their recency order.
		modelAt := make(map[string]time.Time)
		var modelOrder []string
		modelDelete := func(k string) {
			delete(modelAt, k)
			if idx := slices.Index(modelOrder, k); idx >= 0 {
				modelOrder = append(modelOrder[:idx], modelOrder[idx+1:]...)
			}
		}
		modelReserve := func(keep string) {
			for len(modelAt) >= maxEntries {
				if len(modelOrder) == 0 {
					break
				}
				evict := modelOrder[0]
				if evict == keep {
					break
				}
				modelOrder = modelOrder[1:]
				delete(modelAt, evict)
			}
		}
		modelTouch := func(k string, at time.Time) {
			modelAt[k] = at
			if idx := slices.Index(modelOrder, k); idx >= 0 {
				modelOrder = append(modelOrder[:idx], modelOrder[idx+1:]...)
			}
			modelOrder = append(modelOrder, k)
			for len(modelAt) > maxEntries {
				evict := modelOrder[0]
				modelOrder = modelOrder[1:]
				delete(modelAt, evict)
			}
		}

		keys := []string{"k0", "k1", "k2", "k3", "k4", "k5"}
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			cur = cur.Add(time.Duration(rapid.IntRange(0, 4).Draw(rt, "dt")) * time.Second)
			key := rapid.SampledFrom(keys).Draw(rt, "key")
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // mark
				d.mark(key)
				modelTouch(key, cur)
			case 1: // seen
				got := d.seen(key)
				at, ok := modelAt[key]
				want := ok && cur.Sub(at) <= ttl
				if ok && !want {
					modelDelete(key)
				}
				if got != want {
					rt.Fatalf("seen(%q) = %v, want %v (cur=%v modelAt=%v order=%v)", key, got, want, cur, modelAt, modelOrder)
				}
			case 2: // do succeeding with optional execution duration
				dur := time.Duration(rapid.IntRange(0, ttlSec+2).Draw(rt, "dur")) * time.Second
				at, ok := modelAt[key]
				active := ok && cur.Sub(at) <= ttl
				called := false
				sent, err := d.do(key, func() error {
					called = true
					cur = cur.Add(dur)
					return nil
				})
				if err != nil {
					rt.Fatalf("do(%q) success path returned err=%v", key, err)
				}
				if active {
					if sent || called {
						rt.Fatalf("do(%q) re-executed active entry: sent=%v called=%v", key, sent, called)
					}
				} else {
					if !sent || !called {
						rt.Fatalf("do(%q) did not execute expired/missing entry: sent=%v called=%v", key, sent, called)
					}
					modelDelete(key)
					modelReserve(key)
					modelTouch(key, cur)
				}
			case 3: // do failing
				at, ok := modelAt[key]
				active := ok && cur.Sub(at) <= ttl
				called := false
				sent, err := d.do(key, func() error {
					called = true
					return errors.New("boom")
				})
				if active {
					if err != nil || sent || called {
						rt.Fatalf("do(%q) failing path on active entry: sent=%v called=%v err=%v", key, sent, called, err)
					}
				} else {
					if err == nil || sent || !called {
						rt.Fatalf("do(%q) failing path on missing/expired entry: sent=%v called=%v err=%v", key, sent, called, err)
					}
					modelDelete(key)
					modelReserve(key)
				}
			case 4: // reset
				d.reset()
				clear(modelAt)
				modelOrder = nil
			}

			// Verify internal invariants match the reference model.
			d.mu.Lock()
			if len(d.entries) != len(modelAt) || len(d.order) != len(modelOrder) {
				gotOrder := slices.Clone(d.order)
				d.mu.Unlock()
				rt.Fatalf("state size mismatch: entries=%d order=%v vs model=%d modelOrder=%v",
					len(d.entries), gotOrder, len(modelAt), modelOrder)
			}
			if !slices.Equal(d.order, modelOrder) {
				gotOrder := slices.Clone(d.order)
				d.mu.Unlock()
				rt.Fatalf("order mismatch: got=%v want=%v", gotOrder, modelOrder)
			}
			for i, k := range d.order {
				e, ok := d.entries[k]
				if !ok || !e.settled || !e.at.Equal(modelAt[k]) {
					d.mu.Unlock()
					rt.Fatalf("entry %q mismatch: got=%+v wantAt=%v", k, e, modelAt[k])
				}
				if i > 0 && e.at.Before(d.entries[d.order[i-1]].at) {
					d.mu.Unlock()
					rt.Fatalf("non-monotonic order at %q", k)
				}
			}
			d.mu.Unlock()
		}
	})
}

func TestSendDedupStateMachineRapid(t *testing.T) {
	unknownData, _ := json.Marshal(SendErrorData{Delivered: "unknown"})
	unknownErr := NewRPCError(ErrCodeInternal, "delivery unknown", unknownData)

	rapid.Check(t, func(rt *rapid.T) {
		ttlSec := rapid.IntRange(1, 6).Draw(rt, "ttlSec")
		maxEntries := rapid.IntRange(1, 5).Draw(rt, "maxEntries")
		ttl := time.Duration(ttlSec) * time.Second
		cur := time.Unix(1_700_000_000, 0)
		d := newSendDedup(ttl, maxEntries, func() time.Time { return cur })

		type modelEntry struct {
			at      time.Time
			ok      bool
			queued  bool
			unknown bool
		}
		model := make(map[string]modelEntry)
		var modelOrder []string
		modelDelete := func(k string) {
			delete(model, k)
			if idx := slices.Index(modelOrder, k); idx >= 0 {
				modelOrder = append(modelOrder[:idx], modelOrder[idx+1:]...)
			}
		}
		modelReserve := func(keep string) {
			for len(model) >= maxEntries {
				if len(modelOrder) == 0 {
					break
				}
				evict := modelOrder[0]
				if evict == keep {
					break
				}
				modelOrder = modelOrder[1:]
				delete(model, evict)
			}
		}
		modelSet := func(k string, e modelEntry) {
			model[k] = e
			if idx := slices.Index(modelOrder, k); idx >= 0 {
				modelOrder = append(modelOrder[:idx], modelOrder[idx+1:]...)
			}
			modelOrder = append(modelOrder, k)
			for len(model) > maxEntries {
				evict := modelOrder[0]
				modelOrder = modelOrder[1:]
				delete(model, evict)
			}
		}

		keys := []string{"m0", "m1", "m2", "m3", "m4", "m5"}
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			cur = cur.Add(time.Duration(rapid.IntRange(0, 4).Draw(rt, "dt")) * time.Second)
			key := rapid.SampledFrom(keys).Draw(rt, "key")
			unseen := rapid.Bool().Draw(rt, "unseen")
			outcomeKind := rapid.IntRange(0, 3).Draw(rt, "outcomeKind") // 0: ok, 1: unknown, 2: ordinary err, 3: timeout err
			execDur := time.Duration(rapid.IntRange(0, ttlSec+2).Draw(rt, "execDur")) * time.Second
			queuedVal := rapid.Bool().Draw(rt, "queuedVal")

			existing, has := model[key]
			shouldReuse := has && !(unseen && existing.unknown) && cur.Sub(existing.at) <= ttl

			called := false
			res, err := d.do(context.Background(), key, unseen, func(context.Context) (SendResult, error) {
				called = true
				cur = cur.Add(execDur)
				switch outcomeKind {
				case 0:
					return SendResult{OK: true, Queued: queuedVal}, nil
				case 1:
					return SendResult{}, unknownErr
				case 2:
					return SendResult{}, NewRPCError("busy", "busy", nil)
				default:
					return SendResult{}, ErrTimeout
				}
			})

			if shouldReuse {
				if called {
					rt.Fatalf("sendDedup(%q, unseen=%v) re-executed active entry %+v", key, unseen, existing)
				}
				if existing.unknown {
					if !isDeliveredUnknown(err) {
						rt.Fatalf("sendDedup(%q) expected cached unknown error, got res=%+v err=%v", key, res, err)
					}
				} else if err != nil || res.OK != existing.ok || res.Queued != existing.queued {
					rt.Fatalf("sendDedup(%q) cached result mismatch: got=(%+v,%v) want=%+v", key, res, err, existing)
				}
			} else {
				if !called {
					rt.Fatalf("sendDedup(%q, unseen=%v) failed to execute (has=%v existing=%+v cur=%v)", key, unseen, has, existing, cur)
				}
				modelDelete(key)
				modelReserve(key)
				switch outcomeKind {
				case 0:
					if err != nil || !res.OK || res.Queued != queuedVal {
						rt.Fatalf("sendDedup(%q) ok mismatch: res=%+v err=%v", key, res, err)
					}
					modelSet(key, modelEntry{at: cur, ok: true, queued: queuedVal})
				case 1:
					if !isDeliveredUnknown(err) {
						rt.Fatalf("sendDedup(%q) expected unknown err, got %v", key, err)
					}
					modelSet(key, modelEntry{at: cur, unknown: true})
				default:
					if err == nil {
						rt.Fatalf("sendDedup(%q) expected error for outcomeKind=%d", key, outcomeKind)
					}
				}
			}

			d.mu.Lock()
			if len(d.entries) != len(model) || !slices.Equal(d.order, modelOrder) {
				gotOrder := slices.Clone(d.order)
				d.mu.Unlock()
				rt.Fatalf("sendDedup state mismatch: entries=%d order=%v vs model=%d modelOrder=%v",
					len(d.entries), gotOrder, len(model), modelOrder)
			}
			for i, k := range d.order {
				e := d.entries[k]
				if !e.settled || !e.at.Equal(model[k].at) {
					d.mu.Unlock()
					rt.Fatalf("sendDedup entry %q mismatch: got=%+v want=%+v", k, e, model[k])
				}
				if i > 0 && e.at.Before(d.entries[d.order[i-1]].at) {
					d.mu.Unlock()
					rt.Fatalf("sendDedup order non-monotonic at %q", k)
				}
			}
			d.mu.Unlock()
		}
	})
}
