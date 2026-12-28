package bot

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"pgregory.net/rapid"
)

type fakeWSTransport struct {
	in  chan []byte
	out chan []byte
}

func newFakeWSTransport() *fakeWSTransport {
	return &fakeWSTransport{
		in:  make(chan []byte, 16),
		out: make(chan []byte, 16),
	}
}

func (f *fakeWSTransport) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case data := <-f.in:
		return websocket.MessageBinary, data, nil
	}
}

func (f *fakeWSTransport) Write(ctx context.Context, _ websocket.MessageType, data []byte) error {
	cp := append([]byte(nil), data...)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case f.out <- cp:
		return nil
	}
}

func pongFrame(service int32, seconds int) []byte {
	f := &botcodec.Frame{
		Service: service,
		Method:  botcodec.FrameControl,
		Headers: []botcodec.Header{{Key: "type", Value: "pong"}},
		Payload: []byte(fmt.Sprintf(`{"PingInterval":%d}`, seconds)),
	}
	return f.Marshal()
}

func TestServeConnReschedulesPingWhenPongShortensInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := newFakeWSTransport()
		c := newConnection(config{
			appID: testAppID,
			now:   time.Now,
			logf:  func(string, ...any) {},
		}, func(context.Context, []byte) ([]byte, error) { return nil, nil })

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
					f, err := botcodec.UnmarshalFrame(raw)
					if err != nil {
						continue
					}
					if f.Method == botcodec.FrameControl && f.Header("type") == "ping" {
						mu.Lock()
						pingTimes = append(pingTimes, time.Now())
						mu.Unlock()
						select {
						case ws.in <- pongFrame(f.Service, 10):
						case <-ctx.Done():
							return
						}
					}
				}
			}
		}()

		errCh := make(chan error, 1)
		go func() {
			errCh <- c.serveConn(ctx, ws, 42, 120)
		}()

		// Advance past 2*10s + 5s = 25s read deadline and across 4 full 10s cycles.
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
			t.Fatalf("ping count = %d, want 5 (at t=0s,10s,20s,30s,40s); offsets=%v", len(got), offsetsSince(start, got))
		}
		for i, ts := range got {
			want := time.Duration(i) * 10 * time.Second
			if d := ts.Sub(start); d != want {
				t.Errorf("ping[%d] at %v, want %v", i, d, want)
			}
		}
	})
}

func TestServeConnLateShortenPingsImmediatelyAndLengthenDefers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := newFakeWSTransport()
		c := newConnection(config{
			appID: testAppID,
			now:   time.Now,
			logf:  func(string, ...any) {},
		}, func(context.Context, []byte) ([]byte, error) { return nil, nil })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var (
			mu        sync.Mutex
			pingTimes []time.Time
		)
		start := time.Now()
		errCh := make(chan error, 1)
		go func() {
			errCh <- c.serveConn(ctx, ws, 42, 120)
		}()

		// First ping goes out immediately at t=0.
		<-ws.out
		mu.Lock()
		pingTimes = append(pingTimes, time.Now())
		mu.Unlock()
		ws.in <- pongFrame(42, 120)

		// 45s into the 120s wait, server lowers PingInterval to 30s. Because 45s >= 30s,
		// the next ping must fire immediately at t=45s rather than waiting until t=120s.
		<-time.After(45 * time.Second)
		synctest.Wait()
		ws.in <- pongFrame(42, 30)
		synctest.Wait()

		select {
		case <-ws.out:
			mu.Lock()
			pingTimes = append(pingTimes, time.Now())
			mu.Unlock()
		default:
			t.Fatal("expected immediate ping after late PingInterval shortening past elapsed time")
		}

		// Reply with a longer interval (90s): no ping should fire at t=45s+30s=75s,
		// and the next ping should arrive at t=45s+90s=135s.
		ws.in <- pongFrame(42, 90)
		<-time.After(50 * time.Second)
		synctest.Wait()
		select {
		case <-ws.out:
			t.Fatalf("unexpected early ping at %v after server lengthened PingInterval to 90s", time.Since(start))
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
		ws.in <- pongFrame(42, 90)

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
			t.Fatalf("pings = %v, want %v", offsetsSince(start, got), wantOffsets)
		}
		for i, want := range wantOffsets {
			if d := got[i].Sub(start); d != want {
				t.Errorf("ping[%d] at %v, want %v", i, d, want)
			}
		}
	})
}

func TestServeConnResetsPingOnReconnectWhenEndpointOmitsInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConnection(config{
			appID: testAppID,
			now:   time.Now,
			logf:  func(string, ...any) {},
		}, func(context.Context, []byte) ([]byte, error) { return nil, nil })

		// First connection raises interval to 300s via pong.
		ws1 := newFakeWSTransport()
		ctx1, cancel1 := context.WithCancel(context.Background())
		done1 := make(chan error, 1)
		go func() { done1 <- c.serveConn(ctx1, ws1, 42, 30) }()
		<-ws1.out
		ws1.in <- pongFrame(42, 300)
		synctest.Wait()
		if got := c.pingInterval(); got != 300*time.Second {
			t.Fatalf("first conn ping = %v, want 300s", got)
		}
		cancel1()
		synctest.Wait()
		<-done1

		// Second connection omits PingInterval (0): must reset to defaultPing (120s), not inherit 300s.
		ws2 := newFakeWSTransport()
		ctx2, cancel2 := context.WithCancel(context.Background())
		done2 := make(chan error, 1)
		go func() { done2 <- c.serveConn(ctx2, ws2, 42, 0) }()
		<-ws2.out
		synctest.Wait()
		if got := c.pingInterval(); got != defaultPing {
			t.Fatalf("reconnected conn ping = %v, want defaultPing (%v)", got, defaultPing)
		}
		cancel2()
		synctest.Wait()
		<-done2
	})
}

func TestWaitNextPingRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		initialSec := rapid.IntRange(10, 600).Draw(rt, "initialSec")
		stepCount := rapid.IntRange(1, 6).Draw(rt, "stepCount")
		type update struct {
			delaySec int
			newSec   int
		}
		updates := make([]update, stepCount)
		for i := range updates {
			updates[i] = update{
				delaySec: rapid.IntRange(0, 60).Draw(rt, fmt.Sprintf("delaySec_%d", i)),
				newSec:   rapid.IntRange(-5, 700).Draw(rt, fmt.Sprintf("newSec_%d", i)),
			}
		}

		synctest.Test(t, func(st *testing.T) {
			c := newConnection(config{now: time.Now}, nil)
			c.mu.Lock()
			c.setPingLocked(initialSec)
			c.mu.Unlock()

			changed := make(chan struct{}, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			sentAt := time.Now()
			firedAt := make(chan time.Time, 1)
			go func() {
				if waitNextPing(ctx, sentAt, time.Now, c.pingInterval, changed) {
					firedAt <- time.Now()
				}
			}()
			synctest.Wait()

			appliedSec := initialSec
			var fired time.Time
			var lastUpdateAt time.Time
			hasFired := false

			for _, u := range updates {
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
				c.mu.Lock()
				didChange := c.setPingLocked(u.newSec)
				cur := c.ping
				c.mu.Unlock()
				if cur < minPing || cur > maxPing {
					st.Fatalf("clamped ping %v outside [%v, %v]", cur, minPing, maxPing)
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
				cur := c.pingInterval()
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

func offsetsSince(start time.Time, times []time.Time) []time.Duration {
	out := make([]time.Duration, len(times))
	for i, ts := range times {
		out[i] = ts.Sub(start)
	}
	return out
}
