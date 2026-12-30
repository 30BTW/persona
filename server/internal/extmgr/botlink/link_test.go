package botlink

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"pgregory.net/rapid"
)

// fakeConn is a controllable connection generation.
type fakeConn struct {
	t            *testing.T
	started      chan struct{}
	canceled     chan struct{}
	release      chan struct{}
	done         chan struct{}
	runs         atomic.Int32
	ignoreCancel bool
	autoExit     bool
	exitDelay    time.Duration
	live         *atomic.Int32
	maxLive      *atomic.Int32
}

func newFakeConn(t *testing.T, ignoreCancel bool) *fakeConn {
	t.Helper()
	return &fakeConn{
		t:            t,
		started:      make(chan struct{}),
		canceled:     make(chan struct{}),
		release:      make(chan struct{}),
		done:         make(chan struct{}),
		ignoreCancel: ignoreCancel,
	}
}

func (c *fakeConn) withTracker(live, maxLive *atomic.Int32) *fakeConn {
	c.live, c.maxLive = live, maxLive
	return c
}

func (c *fakeConn) Run(ctx context.Context) {
	c.runs.Add(1)
	if c.live != nil {
		n := c.live.Add(1)
		for {
			old := c.maxLive.Load()
			if n <= old || c.maxLive.CompareAndSwap(old, n) {
				break
			}
		}
		defer c.live.Add(-1)
	}
	close(c.started)
	go func() {
		select {
		case <-ctx.Done():
			close(c.canceled)
		case <-c.done:
		}
	}()
	if c.autoExit {
		if c.exitDelay > 0 {
			timer := time.NewTimer(c.exitDelay)
			<-timer.C
		}
		select {
		case <-c.release:
		default:
			close(c.release)
		}
	}
	if c.ignoreCancel {
		<-c.release
	} else {
		select {
		case <-c.release:
		case <-ctx.Done():
		}
	}
	close(c.done)
}

func (c *fakeConn) State() botcard.ConnState { return botcard.ConnState{} }

func (c *fakeConn) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-c.started:
	case <-time.After(2 * time.Second):
		t.Fatal("connection Run never started")
	}
}

func (c *fakeConn) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("connection Run never exited")
	}
}

// testLink wires a factory that creates the conn make returns.
func testLink(t *testing.T, wait time.Duration, make func() *fakeConn) *Link {
	t.Helper()
	l := New(func(string, ...any) {}, wait, func(_ botport.Client) Conn { return make() })
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = l.Replace(ctx, func() Target { return TargetOf(nil, false) })
	})
	return l
}

func on() func() Target  { return func() Target { return TargetOf(nil, true) } }
func off() func() Target { return func() Target { return TargetOf(nil, false) } }

func TestReplaceStartsNewOnlyAfterOldExits(t *testing.T) {
	old := newFakeConn(t, true)
	next := newFakeConn(t, false)
	var cur *fakeConn
	l := testLink(t, time.Second, func() *fakeConn {
		if cur == nil {
			return old
		}
		return next
	})
	if !l.Replace(context.Background(), on()) {
		t.Fatal("first generation not started")
	}
	old.waitStarted(t)
	cur = next

	entered := make(chan struct{})
	go func() {
		l.Replace(context.Background(), func() Target {
			close(entered)
			select {
			case <-old.done:
			default:
				t.Error("fetch ran before the old connection exited")
			}
			return TargetOf(nil, true)
		})
	}()

	select {
	case <-next.started:
		t.Fatal("a new connection started while the old one was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(old.release)
	old.waitDone(t)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("fetch was not called after the old connection exited")
	}
	next.waitStarted(t)
	close(next.release)
	next.waitDone(t)
}

func TestReplaceDisabledDuringWaitStartsNothing(t *testing.T) {
	old := newFakeConn(t, true)
	next := newFakeConn(t, false)
	var cur *fakeConn
	l := testLink(t, time.Second, func() *fakeConn {
		if cur == nil {
			return old
		}
		return next
	})
	l.Replace(context.Background(), on())
	old.waitStarted(t)
	cur = next

	var enabled atomic.Bool
	enabled.Store(true)
	done := make(chan bool, 1)
	go func() {
		done <- l.Replace(context.Background(), func() Target { return TargetOf(nil, enabled.Load()) })
	}()
	select {
	case <-old.canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Replace never canceled old generation")
	}
	enabled.Store(false)
	close(old.release)
	old.waitDone(t)
	if started := <-done; started {
		t.Fatal("a disabled bot started a new connection")
	}
	select {
	case <-next.started:
		t.Fatal("a connection was built after disable during the wait")
	case <-time.After(100 * time.Millisecond):
	}
	if l.Current() != nil {
		t.Fatal("current generation not cleared after disable")
	}
}

func TestReplaceTimeoutDoesNotStartNewAndReportsIssue(t *testing.T) {
	stuck := newFakeConn(t, true)
	l := testLink(t, 80*time.Millisecond, func() *fakeConn { return stuck })
	l.Replace(context.Background(), on())
	stuck.waitStarted(t)

	fetched := atomic.Bool{}
	started := l.Replace(context.Background(), func() Target {
		fetched.Store(true)
		return TargetOf(nil, true)
	})
	if started {
		t.Fatal("Replace reported started after timeout")
	}
	if fetched.Load() {
		t.Fatal("fetch must not run on timeout")
	}
	if l.Status().Error() == "" {
		t.Fatal("timeout must record an issue")
	}
	if l.Current() != stuck {
		t.Fatal("the still-running generation stays tracked")
	}

	close(stuck.release)
	stuck.waitDone(t)
}

func TestReplaceShutdownDoesNotWaitFullTimeout(t *testing.T) {
	stuck := newFakeConn(t, true)
	l := testLink(t, 10*time.Second, func() *fakeConn { return stuck })
	l.Replace(context.Background(), on())
	stuck.waitStarted(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan bool, 1)
	go func() { done <- l.Replace(ctx, func() Target { return TargetOf(nil, true) }) }()
	select {
	case started := <-done:
		if started {
			t.Fatal("shutdown started a connection")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown waited for the full timeout")
	}
}

func TestStopClears(t *testing.T) {
	conn := newFakeConn(t, false)
	l := testLink(t, time.Second, func() *fakeConn { return conn })
	l.Replace(context.Background(), on())
	conn.waitStarted(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l.Replace(ctx, off())
	conn.waitDone(t)
	if l.Current() != nil {
		t.Fatal("canceled replacement left a generation")
	}
}

// TestReplaceInterleavingsRapid randomizes exit timing and settings changes
// (including disable) during the wait; at most one Run is live and the target
// fetched after exit decides the generation.
func TestReplaceInterleavingsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var live, maxLive atomic.Int32
		var cur *fakeConn
		l := New(func(string, ...any) {}, 5*time.Second, func(_ botport.Client) Conn {
			c := newFakeConn(t, true).withTracker(&live, &maxLive)
			c.autoExit = true
			c.exitDelay = time.Duration(rapid.IntRange(0, 20).Draw(rt, "next_ms")) * time.Millisecond
			cur = c
			return c
		})
		first := newFakeConn(t, true).withTracker(&live, &maxLive)
		first.autoExit = true
		first.exitDelay = time.Duration(rapid.IntRange(0, 20).Draw(rt, "exit_ms")) * time.Millisecond
		if !l.Replace(context.Background(), on()) {
			t.Fatal("first generation not started")
		}
		cur = first

		var mu sync.Mutex
		enabled := true
		writeMS := rapid.IntRange(0, 20).Draw(rt, "write_ms")
		disable := rapid.Bool().Draw(rt, "disable")
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			if writeMS > 0 {
				timer := time.NewTimer(time.Duration(writeMS) * time.Millisecond)
				<-timer.C
			}
			mu.Lock()
			if disable {
				enabled = false
			}
			mu.Unlock()
		}()

		var fetchedOn bool
		started := l.Replace(context.Background(), func() Target {
			mu.Lock()
			defer mu.Unlock()
			fetchedOn = enabled
			return TargetOf(nil, enabled)
		})
		<-writerDone

		if maxLive.Load() > 1 {
			t.Fatalf("observed %d concurrent Runs", maxLive.Load())
		}
		if fetchedOn {
			if !started || l.Current() != cur {
				t.Fatal("enabled target did not start the fetched connection")
			}
		} else {
			if started || l.Current() != nil {
				t.Fatal("disabled target started or kept a connection")
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = l.Replace(ctx, off())
	})
}

// The root publishes the target client before Replace waits. These cases pin
// that the client is visible immediately while the old generation is still
// exiting, and stays published after a timeout.
func TestClientSwapIsImmediateDuringWait(t *testing.T) {
	old := newFakeConn(t, true)
	oldUsed := false
	var next *fakeConn
	l := testLink(t, time.Second, func() *fakeConn {
		if !oldUsed {
			oldUsed = true
			return old
		}
		if next == nil {
			next = newFakeConn(t, false)
		}
		return next
	})
	l.Replace(context.Background(), on())
	old.waitStarted(t)

	newClient := botport.New("app", "secret", "https://example.invalid")
	l.SetClient(newClient)
	go l.Replace(context.Background(), on())
	if l.Client() != newClient {
		t.Fatal("the new client must be visible while the old connection exits")
	}
	close(old.release)
	old.waitDone(t)
}

func TestClientClearedImmediatelyOnDisable(t *testing.T) {
	old := newFakeConn(t, true)
	l := testLink(t, time.Second, func() *fakeConn { return old })
	l.Replace(context.Background(), on())
	old.waitStarted(t)

	l.SetClient(nil) // the root publishes the empty target on disable/member
	go l.Replace(context.Background(), off())
	if l.Client() != nil {
		t.Fatal("the client must be cleared immediately on disable")
	}
	close(old.release)
	old.waitDone(t)
}

// Another client ends the running connection before it is published, whoever waits for that end later. The same client
// again, as when the app secret cannot be opened, leaves the connection alone.
func TestAnotherClientEndsTheConnection(t *testing.T) {
	mine, other := botport.New("app", "secret", "https://example.invalid"), botport.New("app", "secret", "https://example.invalid")
	for name, next := range map[string]botport.Client{"none": nil, "another": other} {
		t.Run(name, func(t *testing.T) {
			conn := newFakeConn(t, true)
			l := testLink(t, time.Second, func() *fakeConn { return conn })
			var ended context.Context
			l.newConn = func(botport.Client) Conn { return runFunc(func(ctx context.Context) { ended = ctx; conn.Run(ctx) }) }
			l.Replace(context.Background(), func() Target { return TargetOf(mine, true) })
			conn.waitStarted(t)
			if l.SetClient(mine); ended.Err() != nil {
				t.Fatal("the same client ended the connection")
			}
			if l.SetClient(next); ended.Err() == nil || l.Client() != next {
				t.Fatal("the connection goes on under another client")
			}
			close(conn.release)
			conn.waitDone(t)
		})
	}
}

type runFunc func(context.Context)

func (f runFunc) Run(ctx context.Context) { f(ctx) }
func (runFunc) State() botcard.ConnState  { return botcard.ConnState{} }

func TestTimeoutKeepsPublishedClient(t *testing.T) {
	stuck := newFakeConn(t, true)
	l := testLink(t, 60*time.Millisecond, func() *fakeConn { return stuck })
	l.Replace(context.Background(), on())
	stuck.waitStarted(t)

	published := botport.New("app", "secret", "https://example.invalid")
	l.SetClient(published)
	if l.Replace(context.Background(), on()) {
		t.Fatal("expected timeout")
	}
	if l.Client() != published {
		t.Fatal("a timeout must leave the freshly published client in place")
	}
	close(stuck.release)
	stuck.waitDone(t)
}

// Replace clears the bot identity synchronously so a new app never shows the
// previous bot's name; the host refetches it after the connection starts.
func TestReplaceClearsInfo(t *testing.T) {
	conn := newFakeConn(t, false)
	l := testLink(t, time.Second, func() *fakeConn { return conn })
	l.SetInfo(botcard.BotInfo{OpenID: "ou_old", Name: "Old"})
	l.Replace(context.Background(), on())
	if info := l.Info(); info.OpenID != "" || info.Name != "" {
		t.Fatalf("stale identity not cleared: %+v", info)
	}
}

// lateInfo answers the identity read only after its connection was cancelled.
type lateInfo struct{ botport.Client }

func (lateInfo) BotInfo(ctx context.Context) (botcard.BotInfo, error) {
	<-ctx.Done()
	return botcard.BotInfo{OpenID: "ou_old", Name: "Old"}, nil
}

// An identity read that ends while Replace waits for the old Run must not bring the old bot back.
func TestReplaceDropsLateInfo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := newFakeConn(t, true)
		l := New(t.Logf, time.Minute, func(botport.Client) Conn { return conn })
		l.Replace(context.Background(), func() Target { return TargetOf(lateInfo{}, true) })
		synctest.Wait()
		go l.Replace(context.Background(), func() Target { return TargetOf(nil, false) })
		synctest.Wait()
		if info := l.Info(); info != (botcard.BotInfo{}) {
			t.Errorf("the replaced bot is back: %+v", info)
		}
		close(conn.release)
	})
}
