package serve

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/telegram/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/telegram/internal/proto"
)

type stubWatchEvents struct {
	ran chan struct{}
}

func (e *stubWatchEvents) Watch(context.Context, func(connector.Scope)) error {
	select {
	case e.ran <- struct{}{}:
	default:
	}
	return errors.New("disconnected")
}

// TestWatchStopsBackoffTimerOnCancel verifies the watch loop returns promptly
// when its context is canceled during a long reconnect backoff.
func TestWatchStopsBackoffTimerOnCancel(t *testing.T) {
	oldFirst, oldLast := watchFirst, watchLast
	watchFirst, watchLast = time.Hour, time.Hour
	t.Cleanup(func() {
		watchFirst, watchLast = oldFirst, oldLast
	})

	ctx, cancel := context.WithCancel(context.Background())
	s := &server{ctx: ctx}
	ev := &stubWatchEvents{ran: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.watch(ev)
	}()

	select {
	case <-ev.ran:
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not invoke Watch")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not exit promptly after context cancel")
	}
}

type actionConn struct {
	doFn func(ctx context.Context, name string, args json.RawMessage) (string, error)
}

func (*actionConn) ID() string   { return "example" }
func (*actionConn) Name() string { return "Example" }
func (*actionConn) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{
		connector.CapActions,
		connector.CapLogin,
		connector.CapArchive,
		connector.CapTools,
		connector.CapThreads,
	}}
}
func (*actionConn) Actions() []proto.Tool { return nil }
func (*actionConn) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	return connector.Action{}, "", nil
}
func (a *actionConn) Do(ctx context.Context, name string, args json.RawMessage) (string, error) {
	return a.doFn(ctx, name, args)
}
func (*actionConn) LoginStep(context.Context, string, map[string]string) (connector.Prompt, error) {
	return connector.Prompt{}, nil
}
func (*actionConn) Logout(context.Context) error { return nil }
func (*actionConn) Changes(context.Context, string, int) ([]connector.ChatBatch, string, bool, error) {
	return nil, "", false, nil
}
func (*actionConn) Tools() []proto.Tool { return nil }
func (*actionConn) Call(context.Context, string, json.RawMessage) (string, error) {
	return "", nil
}
func (*actionConn) Thread(context.Context, string, string, int) (connector.ThreadPage, error) {
	return connector.ThreadPage{}, nil
}
func (*actionConn) Media(context.Context, string) (connector.Media, error) {
	return connector.Media{}, nil
}

// TestWritesDoRecoversPanicAndUnblocksWaiters verifies that a panic inside an
// actions.do callback does not deadlock waiting retries or permanently wedge
// the request_id in the running table.
func TestWritesDoRecoversPanicAndUnblocksWaiters(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	c := &actionConn{
		doFn: func(context.Context, string, json.RawMessage) (string, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
				panic("simulated write panic")
			}
			return "recovered-ok", nil
		},
	}
	s := &server{c: c}
	params := json.RawMessage(`{"name":"example_send","args":{},"request_id":"req-panic"}`)

	type outcome struct {
		out      any
		err      error
		panicked any
	}
	firstCh := make(chan outcome, 1)
	go func() {
		var o outcome
		defer func() {
			if r := recover(); r != nil {
				o.panicked = r
			}
			firstCh <- o
		}()
		o.out, o.err = s.handle(context.Background(), MDo, params)
	}()

	<-started

	// Launch a concurrent duplicate retry that will park on the in-flight entry.
	waiterCh := make(chan outcome, 1)
	go func() {
		out, err := s.handle(context.Background(), MDo, params)
		waiterCh <- outcome{out: out, err: err}
	}()

	// Synchronize deterministically until the duplicate request has attached
	// as a waiter on the in-flight entry before releasing the panic.
	for {
		s.once.mu.Lock()
		cur := s.once.running["req-panic"]
		waiting := cur != nil && cur.waiters == 1
		s.once.mu.Unlock()
		if waiting {
			break
		}
		runtime.Gosched()
	}
	close(release)

	select {
	case got := <-firstCh:
		if got.panicked != nil {
			t.Fatalf("first actions.do propagated panic instead of recovering: %v", got.panicked)
		}
		if got.err == nil {
			t.Fatal("first actions.do succeeded after panic, want error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first actions.do timed out")
	}

	select {
	case got := <-waiterCh:
		if got.err == nil {
			t.Fatalf("duplicate waiter succeeded after panic: %+v", got.out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("duplicate waiter deadlocked after in-flight panic")
	}

	// Because the panicked run must not be cached, a subsequent retry runs cleanly.
	out, err := s.handle(context.Background(), MDo, params)
	if err != nil {
		t.Fatalf("retry after panic failed: %v", err)
	}
	res, ok := out.(CallResult)
	if !ok || res.Text != "recovered-ok" {
		t.Fatalf("retry after panic = %+v, want recovered-ok", out)
	}
}

// TestWritesDoWaiterRespectsContextCancel verifies that a duplicate actions.do
// waiting on an in-flight write returns promptly when its own context cancels.
func TestWritesDoWaiterRespectsContextCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	c := &actionConn{
		doFn: func(context.Context, string, json.RawMessage) (string, error) {
			close(started)
			<-release
			return "done", nil
		},
	}
	s := &server{c: c}
	params := json.RawMessage(`{"name":"example_send","args":{},"request_id":"req-cancel"}`)

	firstDone := make(chan error, 1)
	go func() {
		_, err := s.handle(context.Background(), MDo, params)
		firstDone <- err
	}()
	<-started

	waitCtx, cancel := context.WithCancel(context.Background())
	waitDone := make(chan error, 1)
	go func() {
		_, err := s.handle(waitCtx, MDo, params)
		waitDone <- err
	}()
	cancel()

	select {
	case err := <-waitDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("canceled waiter blocked until in-flight write completed")
	}

	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first write err = %v", err)
	}
}

// TestHandleRejectsNonObjectParams verifies that RPC methods strictly require
// a single JSON object (rejecting null, arrays, primitives, and trailing data)
// while still allowing additive unknown fields for rolling upgrades.
func TestHandleRejectsNonObjectParams(t *testing.T) {
	c := &actionConn{doFn: func(context.Context, string, json.RawMessage) (string, error) { return "ok", nil }}
	s := &server{c: c}
	ctx := context.Background()

	badParams := []string{
		`null`,
		`[]`,
		`"hello"`,
		`42`,
		`true`,
		`{} {}`,
		`{} trailing`,
	}
	for _, method := range []string{MLoginStep, MChanges, MCall, MDescribe, MThread, MMedia, MDo} {
		for _, raw := range badParams {
			if _, err := s.handle(ctx, method, json.RawMessage(raw)); err == nil {
				t.Errorf("%s accepted non-object/trailing params %s", method, raw)
			}
		}
	}

	// Additive unknown fields must remain accepted for rolling-upgrade compatibility.
	if _, err := s.handle(ctx, MLoginStep, json.RawMessage(`{"contribution":"example","step":"","future_field":true}`)); err != nil {
		t.Fatalf("additive field on %s rejected: %v", MLoginStep, err)
	}
	// Empty params remain accepted for parameterless and all-optional methods.
	if _, err := s.handle(ctx, MStatus, nil); err != nil {
		t.Fatalf("empty params on %s rejected: %v", MStatus, err)
	}
	if _, err := s.handle(ctx, MChanges, nil); err != nil {
		t.Fatalf("empty params on %s rejected: %v", MChanges, err)
	}
	if _, err := s.handle(ctx, MDo, json.RawMessage(`{"name":"x","request_id":"r1","future":1}`)); err != nil {
		t.Fatalf("additive field on %s rejected: %v", MDo, err)
	}
	// Non-object params must also be rejected on parameterless methods.
	if _, err := s.handle(ctx, MStatus, json.RawMessage(`null`)); err == nil || !strings.Contains(err.Error(), "object") {
		t.Fatalf("status with null params = %v, want object error", err)
	}

	// Duplicate and case/Unicode SimpleFold colliding top-level keys must be
	// rejected across RPC methods to prevent struct-field shadowing differentials.
	foldedCases := []struct {
		method string
		raw    string
	}{
		{MDo, `{"contribution":"example","name":"example_send","request_id":"r1","reque\u017ft_id":"r2","args":{}}`},
		{MDo, `{"contribution":"example","name":"example_send","request_id":"r1","REQUEST_ID":"r2","args":{}}`},
		{MDo, `{"contribution":"example","Contribution":"other","name":"example_send","request_id":"r1","args":{}}`},
		{MStatus, `{"contribution":"example","Contribution":"other"}`},
		{MStatus, `{"contribution":"example","key":"a","\u212aey":"b"}`},
		{MLoginStep, `{"step":"phone","\u017ftep":"code"}`},
	}
	for _, tc := range foldedCases {
		if _, err := s.handle(ctx, tc.method, json.RawMessage(tc.raw)); err == nil || !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			t.Errorf("%s(%s): err = %v, want duplicate field rejection", tc.method, tc.raw, err)
		}
	}
}
