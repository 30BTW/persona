package feishubot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"pgregory.net/rapid"
)

type fakeWSTransport struct {
	in     chan []byte
	out    chan []byte
	readCh chan error
	closed atomic.Bool

	writeHook func(ctx context.Context, data []byte) error
}

func newFakeWSTransport() *fakeWSTransport {
	return &fakeWSTransport{
		in:     make(chan []byte, 16),
		out:    make(chan []byte, 16),
		readCh: make(chan error, 4),
	}
}

func (f *fakeWSTransport) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case err := <-f.readCh:
		return 0, nil, err
	case data := <-f.in:
		return websocket.MessageBinary, data, nil
	}
}

func (f *fakeWSTransport) Write(ctx context.Context, _ websocket.MessageType, data []byte) error {
	if f.writeHook != nil {
		return f.writeHook(ctx, data)
	}
	cp := append([]byte(nil), data...)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case f.out <- cp:
		return nil
	}
}

func (f *fakeWSTransport) CloseNow() error {
	f.closed.Store(true)
	return nil
}

func testPongFrame(service int32, seconds int) []byte {
	f := &Frame{
		Service: service,
		Method:  frameControl,
		Headers: []Header{{Key: "type", Value: "pong"}},
		Payload: []byte(fmt.Sprintf(`{"PingInterval":%d}`, seconds)),
	}
	return f.Marshal()
}

func testPingOffsets(start time.Time, times []time.Time) []time.Duration {
	out := make([]time.Duration, len(times))
	for i, ts := range times {
		out[i] = ts.Sub(start)
	}
	return out
}

func TestConfigureReturnsPingChangedOnlyWhenClampedPingChanges(t *testing.T) {
	c := NewConn(nil, nil, nil)
	if c.configure(nil) {
		t.Fatal("configure(nil) returned pingChanged=true, want false")
	}
	if c.configure(&clientConfig{PingInterval: 0}) {
		t.Fatal("configure(0) returned pingChanged=true, want false")
	}
	if c.configure(&clientConfig{PingInterval: -10}) {
		t.Fatal("configure(-10) returned pingChanged=true, want false")
	}
	if c.configure(&clientConfig{PingInterval: int(defaultPing / time.Second)}) {
		t.Fatal("configure(defaultPing) returned pingChanged=true for unchanged interval")
	}
	if c.configure(&clientConfig{ReconnectInterval: 25, ReconnectNonce: 10}) {
		t.Fatal("reconnect-only configure returned pingChanged=true, want false")
	}
	if !c.configure(&clientConfig{PingInterval: 1}) {
		t.Fatal("configure(1 -> 10s) returned pingChanged=false, want true")
	}
	if c.configure(&clientConfig{PingInterval: 5}) {
		t.Fatal("configure(5 -> 10s) returned pingChanged=true when clamped value stayed 10s")
	}
	if c.configure(&clientConfig{PingInterval: 10}) {
		t.Fatal("configure(10 -> 10s) returned pingChanged=true when clamped value stayed 10s")
	}
	if !c.configure(&clientConfig{PingInterval: 600}) {
		t.Fatal("configure(600 -> 600s) returned pingChanged=false, want true")
	}
	if c.configure(&clientConfig{PingInterval: 9999}) {
		t.Fatal("configure(9999 -> 600s) returned pingChanged=true when clamped value stayed 600s")
	}
}

func TestServeConnReschedulesPingWhenPongShortensInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := newFakeWSTransport()
		c := NewConn(nil, func(context.Context, []byte) (any, error) { return nil, nil }, nil)
		c.configure(&clientConfig{PingInterval: 120})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var (
			mu        sync.Mutex
			pingTimes []time.Time
		)
		start := time.Now()
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			for {
				select {
				case <-ctx.Done():
					return
				case raw := <-ws.out:
					f, err := UnmarshalFrame(raw)
					if err != nil {
						continue
					}
					if f.Method == frameControl && f.Header("type") == "ping" {
						mu.Lock()
						pingTimes = append(pingTimes, time.Now())
						mu.Unlock()
						select {
						case ws.in <- testPongFrame(f.Service, 10):
						case <-ctx.Done():
							return
						}
					}
				}
			}
		}()

		errCh := make(chan error, 1)
		go func() {
			errCh <- c.serveConn(ctx, ws, 42, false)
		}()

		// Advance past the shortened read deadline (2*10s + 5s = 25s) and across 4 full 10s cycles.
		<-time.After(45 * time.Second)
		synctest.Wait()

		select {
		case err := <-errCh:
			t.Fatalf("healthy idle connection dropped after pong shortened PingInterval from 120s to 10s: %v", err)
		default:
		}

		cancel()
		synctest.Wait()
		<-errCh
		<-srvDone

		mu.Lock()
		got := append([]time.Time(nil), pingTimes...)
		mu.Unlock()
		if len(got) != 5 {
			t.Fatalf("ping count = %d, want 5 (at t=0s,10s,20s,30s,40s); offsets=%v", len(got), testPingOffsets(start, got))
		}
		for i, ts := range got {
			want := time.Duration(i) * 10 * time.Second
			if d := ts.Sub(start); d != want {
				t.Errorf("ping[%d] at %v, want %v", i, d, want)
			}
		}
	})
}

func TestServeConnOverdueShortenPingsImmediatelyAndLengthenDefers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := newFakeWSTransport()
		c := NewConn(nil, func(context.Context, []byte) (any, error) { return nil, nil }, nil)
		c.configure(&clientConfig{PingInterval: 120})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var (
			mu        sync.Mutex
			pingTimes []time.Time
		)
		start := time.Now()
		errCh := make(chan error, 1)
		go func() {
			errCh <- c.serveConn(ctx, ws, 42, false)
		}()

		// Initial ping goes out immediately at t=0.
		<-ws.out
		mu.Lock()
		pingTimes = append(pingTimes, time.Now())
		mu.Unlock()
		ws.in <- testPongFrame(42, 120)

		// 45s into the 120s wait, server lowers PingInterval to 30s. Because 45s >= 30s,
		// the next ping must fire immediately at t=45s instead of waiting until t=120s.
		<-time.After(45 * time.Second)
		synctest.Wait()
		ws.in <- testPongFrame(42, 30)
		synctest.Wait()

		select {
		case <-ws.out:
			mu.Lock()
			pingTimes = append(pingTimes, time.Now())
			mu.Unlock()
		default:
			t.Fatal("expected immediate ping after overdue PingInterval shortening")
		}

		// Reply with a longer interval (90s): no ping at t=45s+30s=75s,
		// and the next ping arrives at t=45s+90s=135s.
		ws.in <- testPongFrame(42, 90)
		<-time.After(50 * time.Second)
		synctest.Wait()
		select {
		case <-ws.out:
			t.Fatalf("unexpected early ping at %v after lengthening PingInterval to 90s", time.Since(start))
		default:
		}

		<-time.After(40 * time.Second)
		synctest.Wait()
		select {
		case <-ws.out:
			mu.Lock()
			pingTimes = append(pingTimes, time.Now())
			mu.Unlock()
		default:
			t.Fatalf("expected ping at %v after lengthened 90s interval elapsed", time.Since(start))
		}
		ws.in <- testPongFrame(42, 90)

		select {
		case err := <-errCh:
			t.Fatalf("connection unexpectedly ended: %v", err)
		default:
		}

		cancel()
		synctest.Wait()
		<-errCh

		mu.Lock()
		got := append([]time.Time(nil), pingTimes...)
		mu.Unlock()
		wantOffsets := []time.Duration{0, 45 * time.Second, 135 * time.Second}
		if len(got) != len(wantOffsets) {
			t.Fatalf("pings = %v, want %v", testPingOffsets(start, got), wantOffsets)
		}
		for i, want := range wantOffsets {
			if d := got[i].Sub(start); d != want {
				t.Errorf("ping[%d] at %v, want %v", i, d, want)
			}
		}
	})
}

func TestWaitNextPingPreservesPingAfterHookOnReschedule(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cur := 120 * time.Second
	var mu sync.Mutex
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	getInterval := func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}

	waits := make(chan time.Duration, 4)
	ticks := make(chan chan time.Time, 4)
	after := func(d time.Duration) <-chan time.Time {
		waits <- d
		ch := make(chan time.Time, 1)
		ticks <- ch
		return ch
	}

	changed := make(chan struct{}, 1)
	done := make(chan bool, 1)
	go func() {
		done <- waitNextPing(context.Background(), time.Time{}, getNow, getInterval, after, changed)
	}()

	if got := <-waits; got != 120*time.Second {
		t.Fatalf("initial pingAfter wait = %v, want 120s", got)
	}
	firstTick := <-ticks

	// Shorten from 120s to 30s after 10s elapsed -> hook receives updated 20s wait.
	mu.Lock()
	now = now.Add(10 * time.Second)
	cur = 30 * time.Second
	mu.Unlock()
	changed <- struct{}{}

	if got := <-waits; got != 20*time.Second {
		t.Fatalf("rescheduled pingAfter wait = %v, want 20s", got)
	}
	secondTick := <-ticks

	// Stale first channel must no longer fire waitNextPing.
	firstTick <- now
	select {
	case v := <-done:
		t.Fatalf("stale pingAfter channel completed waitNextPing with %v", v)
	default:
	}

	secondTick <- now.Add(20 * time.Second)
	if !<-done {
		t.Fatal("waitNextPing returned false on rescheduled pingAfter tick")
	}
}

func TestOnceWithWaitPropagatesDialRetryAfter(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		headers    map[string]string
		wantWait   time.Duration
		wantStatus string
	}{
		{
			name:       "http 429 Retry-After",
			status:     http.StatusTooManyRequests,
			headers:    map[string]string{"Retry-After": "47"},
			wantWait:   47 * time.Second,
			wantStatus: "429",
		},
		{
			name:       "http 429 X-Ogw-Ratelimit-Reset",
			status:     http.StatusTooManyRequests,
			headers:    map[string]string{"X-Ogw-Ratelimit-Reset": "33"},
			wantWait:   33 * time.Second,
			wantStatus: "429",
		},
		{
			name:   "http 429 picks longer of Retry-After and X-Ogw-Ratelimit-Reset",
			status: http.StatusTooManyRequests,
			headers: map[string]string{
				"Retry-After":           "15",
				"X-Ogw-Ratelimit-Reset": "42",
			},
			wantWait:   42 * time.Second,
			wantStatus: "429",
		},
		{
			name:       "http 503 Retry-After",
			status:     http.StatusServiceUnavailable,
			headers:    map[string]string{"Retry-After": "29"},
			wantWait:   29 * time.Second,
			wantStatus: "503",
		},
		{
			name:       "http 500 without backoff header",
			status:     http.StatusInternalServerError,
			headers:    nil,
			wantWait:   0,
			wantStatus: "500",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/callback/ws/endpoint":
					wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=9"
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{"URL": wsURL},
					})
				case "/ws":
					for k, v := range tc.headers {
						w.Header().Set(k, v)
					}
					w.WriteHeader(tc.status)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			c := NewConn(New("cli_test", "secret_test", srv.URL), nil, nil)
			wait, err := c.onceWithWait(t.Context())
			if err == nil {
				t.Fatal("expected dial error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantStatus) {
				t.Fatalf("error = %q, want status %s", err.Error(), tc.wantStatus)
			}
			if wait != tc.wantWait {
				t.Fatalf("retry wait = %v, want %v", wait, tc.wantWait)
			}
		})
	}

	t.Run("Run honors WS dial 429 Retry-After in reconnect delay", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/callback/ws/endpoint":
				wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=9"
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{"URL": wsURL},
				})
			case "/ws":
				w.Header().Set("Retry-After", "47")
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c := NewConn(New("cli_test", "secret_test", srv.URL), nil, nil)
		c.randInt64N = func(int64) int64 { return 0 }
		waits := make(chan time.Duration, 1)
		c.reconnectAfter = func(d time.Duration) <-chan time.Time {
			waits <- d
			return make(chan time.Time)
		}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(ctx)
		}()

		select {
		case got := <-waits:
			if got != 47*time.Second {
				t.Fatalf("reconnect delay = %v, want 47s", got)
			}
		case <-time.After(5 * time.Second):
			cancel()
			<-done
			t.Fatal("timed out waiting for reconnect delay")
		}
		cancel()
		<-done
	})
}

func TestServeConnWaitsForPingGoroutineTeardownOnDisconnect(t *testing.T) {
	t.Run("blocks return until in-flight ping write exits after close and cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ws := newFakeWSTransport()
			writeStarted := make(chan struct{})
			writeCanceled := make(chan struct{})
			allowWriteExit := make(chan struct{})
			var writeExited atomic.Bool

			ws.writeHook = func(ctx context.Context, _ []byte) error {
				close(writeStarted)
				<-ctx.Done()
				close(writeCanceled)
				<-allowWriteExit
				writeExited.Store(true)
				return ctx.Err()
			}

			c := NewConn(nil, func(context.Context, []byte) (any, error) { return nil, nil }, nil)
			errCh := make(chan error, 1)
			go func() {
				errCh <- c.serveConn(context.Background(), ws, 42, false)
			}()

			<-writeStarted
			ws.readCh <- errors.New("peer reset")
			<-writeCanceled
			synctest.Wait()

			if !ws.closed.Load() {
				t.Fatal("expected CloseNow before waiting for ping goroutine teardown")
			}
			select {
			case err := <-errCh:
				t.Fatalf("serveConn returned early before ping goroutine exited: %v", err)
			default:
			}

			close(allowWriteExit)
			synctest.Wait()

			err := <-errCh
			if err == nil {
				t.Fatal("expected disconnect error from serveConn")
			}
			if !writeExited.Load() {
				t.Fatal("serveConn returned before ping goroutine completed")
			}
		})
	})

	t.Run("exits ping goroutine cleanly when idle in waitNextPing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ws := newFakeWSTransport()
			c := NewConn(nil, func(context.Context, []byte) (any, error) { return nil, nil }, nil)
			c.configure(&clientConfig{PingInterval: 120})

			errCh := make(chan error, 1)
			go func() {
				errCh <- c.serveConn(context.Background(), ws, 42, false)
			}()

			<-ws.out
			synctest.Wait()

			ws.readCh <- errors.New("connection closed")
			synctest.Wait()

			err := <-errCh
			if err == nil || !strings.Contains(err.Error(), "connection closed") {
				t.Fatalf("serveConn err = %v, want connection closed", err)
			}
			if !ws.closed.Load() {
				t.Fatal("expected CloseNow on disconnect")
			}
			// synctest.Test verifies zero goroutines remain running in the bubble on return.
		})
	})
}

func TestRapidNextPingWait(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	boundaryIntervals := []time.Duration{
		math.MinInt64,
		-time.Hour,
		-1,
		0,
		1,
		time.Second,
		minPingSec * time.Second,
		defaultPing,
		maxPingSec * time.Second,
		time.Duration(math.MaxInt64 / 2),
		time.Duration(math.MaxInt64),
	}
	boundaryYearOffsets := []int{-500, -300, -1, 0, 1, 300, 500}

	rapid.Check(t, func(rt *rapid.T) {
		var interval time.Duration
		if rapid.Bool().Draw(rt, "boundaryInterval") {
			interval = rapid.SampledFrom(boundaryIntervals).Draw(rt, "intervalBoundary")
		} else {
			interval = time.Duration(rapid.Int64().Draw(rt, "intervalAny"))
		}

		sentAt := base.AddDate(rapid.IntRange(-20, 20).Draw(rt, "sentYear"), 0, 0).
			Add(time.Duration(rapid.Int64Range(-1e12, 1e12).Draw(rt, "sentJitter")))

		var now time.Time
		switch rapid.IntRange(0, 5).Draw(rt, "clockCase") {
		case 0:
			// Clock rollback (small or extreme, including >292y Sub saturation).
			years := rapid.SampledFrom(boundaryYearOffsets[:3]).Draw(rt, "backYears")
			now = sentAt.AddDate(years, 0, 0).Add(-time.Duration(rapid.Int64Range(1, 1e12).Draw(rt, "backNs")))
		case 1:
			// Exact same timestamp.
			now = sentAt
		case 2:
			// Normal elapsed within [0, interval).
			if interval > 1 {
				elapsed := time.Duration(rapid.Int64Range(0, int64(interval-1)).Draw(rt, "normalElapsed"))
				now = sentAt.Add(elapsed)
			} else {
				now = sentAt
			}
		case 3:
			// Overdue wait (elapsed >= interval, including extreme forward jumps).
			if interval > 0 && interval <= time.Duration(math.MaxInt64/2) {
				extra := time.Duration(rapid.Int64Range(0, int64(interval)).Draw(rt, "overdueExtra"))
				now = sentAt.Add(interval).Add(extra)
			} else {
				now = sentAt.AddDate(rapid.SampledFrom(boundaryYearOffsets[4:]).Draw(rt, "fwdYears"), 0, 0)
			}
		case 4:
			// Extreme year offset (tests Sub saturation without overflow).
			now = sentAt.AddDate(rapid.SampledFrom(boundaryYearOffsets).Draw(rt, "extremeYears"), 0, 0)
		default:
			// Arbitrary +/- nanosecond delta.
			now = sentAt.Add(time.Duration(rapid.Int64().Draw(rt, "anyDelta")))
		}

		got := nextPingWait(sentAt, now, interval)
		if interval <= 0 {
			if got != 0 {
				rt.Fatalf("nextPingWait(%v, %v, %v) = %v, want 0 for non-positive interval", sentAt, now, interval, got)
			}
			return
		}
		if got < 0 || got > interval {
			rt.Fatalf("nextPingWait(%v, %v, %v) = %v, outside [0, %v]", sentAt, now, interval, got, interval)
		}
		elapsed := now.Sub(sentAt)
		switch {
		case elapsed < 0:
			if got != interval {
				rt.Fatalf("rollback nextPingWait = %v, want full interval %v (elapsed=%v)", got, interval, elapsed)
			}
		case elapsed >= interval:
			if got != 0 {
				rt.Fatalf("overdue nextPingWait = %v, want 0 (elapsed=%v, interval=%v)", got, elapsed, interval)
			}
		default:
			want := interval - elapsed
			if got != want {
				rt.Fatalf("normal nextPingWait = %v, want %v (elapsed=%v, interval=%v)", got, want, elapsed, interval)
			}
		}
	})
}

func TestRapidWaitNextPingReschedule(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initialSec := rapid.IntRange(minPingSec, maxPingSec).Draw(rt, "initialSec")
		stepCount := rapid.IntRange(1, 6).Draw(rt, "stepCount")
		type step struct {
			delaySec int
			newSec   int
		}
		steps := make([]step, stepCount)
		for i := range steps {
			steps[i] = step{
				delaySec: rapid.IntRange(0, 60).Draw(rt, fmt.Sprintf("delaySec_%d", i)),
				newSec:   rapid.IntRange(-5, 700).Draw(rt, fmt.Sprintf("newSec_%d", i)),
			}
		}

		synctest.Test(t, func(st *testing.T) {
			c := NewConn(nil, nil, nil)
			c.configure(&clientConfig{PingInterval: initialSec})

			changed := make(chan struct{}, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			sentAt := time.Now()
			firedAt := make(chan time.Time, 1)
			go func() {
				if waitNextPing(ctx, sentAt, time.Now, c.pingEvery, nil, changed) {
					firedAt <- time.Now()
				}
			}()
			synctest.Wait()

			appliedSec := initialSec
			var fired time.Time
			var lastUpdateAt time.Time
			hasFired := false

			for _, u := range steps {
				if u.delaySec > 0 {
					<-time.After(time.Duration(u.delaySec) * time.Second)
					synctest.Wait()
				}
				select {
				case fired = <-firedAt:
					hasFired = true
				default:
				}
				if hasFired {
					break
				}
				didChange := c.configure(&clientConfig{PingInterval: u.newSec})
				cur := c.pingEvery()
				if cur < minPingSec*time.Second || cur > maxPingSec*time.Second {
					st.Fatalf("clamped ping %v outside [%ds, %ds]", cur, minPingSec, maxPingSec)
				}
				if u.newSec > 0 {
					appliedSec = int(cur / time.Second)
				}
				if didChange {
					lastUpdateAt = time.Now()
					select {
					case changed <- struct{}{}:
					default:
					}
					synctest.Wait()
				}
				select {
				case fired = <-firedAt:
					hasFired = true
				default:
				}
				if hasFired {
					break
				}
			}

			if !hasFired {
				cur := c.pingEvery()
				remain := nextPingWait(sentAt, time.Now(), cur)
				<-time.After(remain)
				synctest.Wait()
				select {
				case fired = <-firedAt:
					hasFired = true
				default:
					st.Fatalf("waitNextPing did not fire after remaining %v (cur=%v, elapsed=%v)", remain, cur, time.Since(sentAt))
				}
			}

			cur := time.Duration(appliedSec) * time.Second
			elapsed := fired.Sub(sentAt)
			want := cur
			if !lastUpdateAt.IsZero() && lastUpdateAt.Sub(sentAt) > want {
				want = lastUpdateAt.Sub(sentAt)
			}
			if elapsed != want {
				st.Fatalf("waitNextPing fired at %v, want %v (active interval=%v, lastUpdate=%v)", elapsed, want, cur, lastUpdateAt.Sub(sentAt))
			}
		})
	})
}
