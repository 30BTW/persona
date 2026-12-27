package serve

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/proto"
)

type stubActionConn struct {
	mu    sync.Mutex
	calls []string
	onDo  func(ctx context.Context, name string, args json.RawMessage) (string, error)
}

func (*stubActionConn) ID() string   { return "whatsapp" }
func (*stubActionConn) Name() string { return "WhatsApp" }
func (*stubActionConn) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities: []connector.Capability{connector.CapActions},
	}
}
func (*stubActionConn) Actions() []proto.Tool {
	return []proto.Tool{{Name: "whatsapp_send"}}
}
func (*stubActionConn) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: "whatsapp_send", Visible: "Alice"}, "send", nil
}
func (c *stubActionConn) Do(ctx context.Context, name string, args json.RawMessage) (string, error) {
	c.mu.Lock()
	c.calls = append(c.calls, name+":"+string(args))
	fn := c.onDo
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, name, args)
	}
	return "ok:" + name + ":" + string(args), nil
}

func TestWritesPanicWakesWaitersAndAllowsRetry(t *testing.T) {
	waiterQueued := make(chan struct{})
	var queueOnce sync.Once
	w := writes{
		onWait: func() {
			queueOnce.Do(func() { close(waiterQueued) })
		},
	}
	leaderEntered := make(chan struct{})
	releaseLeader := make(chan struct{})
	var leaderPanicked atomic.Bool

	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		defer func() {
			if r := recover(); r != nil {
				leaderPanicked.Store(true)
			}
		}()
		_, _ = w.do("panic-req", func() (CallResult, error) {
			close(leaderEntered)
			<-releaseLeader
			panic("boom")
		})
	}()

	<-leaderEntered

	waiterDone := make(chan error, 1)
	go func() {
		_, err := w.do("panic-req", func() (CallResult, error) {
			return CallResult{Text: "unexpected"}, nil
		})
		waiterDone <- err
	}()

	<-waiterQueued
	close(releaseLeader)

	select {
	case <-leaderDone:
	case <-time.After(2 * time.Second):
		t.Fatal("leader goroutine did not finish after panic")
	}
	if !leaderPanicked.Load() {
		t.Fatal("expected leader panic to propagate")
	}

	select {
	case err := <-waiterDone:
		if err == nil {
			t.Fatal("waiter succeeded despite leader panic; expected error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter deadlocked after leader panic")
	}

	// Subsequent retry with the same request ID must not deadlock and must succeed.
	retryDone := make(chan CallResult, 1)
	retryErr := make(chan error, 1)
	go func() {
		res, err := w.do("panic-req", func() (CallResult, error) {
			return CallResult{Text: "recovered"}, nil
		})
		retryDone <- res
		retryErr <- err
	}()

	select {
	case res := <-retryDone:
		err := <-retryErr
		if err != nil || res.Text != "recovered" {
			t.Fatalf("retry after panic: res=%+v err=%v", res, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("retry after panic deadlocked")
	}
}

func TestActionsDoWaiterHonorsContextCancelAndRejectsParamMismatch(t *testing.T) {
	leaderEntered := make(chan struct{})
	releaseLeader := make(chan struct{})
	var doCount atomic.Int32
	conn := &stubActionConn{
		onDo: func(_ context.Context, name string, args json.RawMessage) (string, error) {
			if doCount.Add(1) == 1 {
				close(leaderEntered)
				<-releaseLeader
			}
			return "sent:" + string(args), nil
		},
	}
	s := &server{c: conn}

	argsA := json.RawMessage(`{"name":"whatsapp_send","request_id":"req-1","args":{"chat":"a@s.whatsapp.net","text":"hello"}}`)
	argsB := json.RawMessage(`{"name":"whatsapp_send","request_id":"req-1","args":{"chat":"b@s.whatsapp.net","text":"evil"}}`)

	leaderOut := make(chan error, 1)
	go func() {
		_, err := s.handle(context.Background(), MDo, argsA)
		leaderOut <- err
	}()
	<-leaderEntered

	// Waiter with cancelled context must return context.Canceled promptly while leader is blocked.
	wctx, cancel := context.WithCancel(context.Background())
	waiterErr := make(chan error, 1)
	go func() {
		_, err := s.handle(wctx, MDo, argsA)
		waiterErr <- err
	}()
	cancel()
	select {
	case err := <-waiterErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled waiter returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		close(releaseLeader)
		t.Fatal("waiter ignored context cancellation while leader was in flight")
	}

	// Conflicting parameters on same in-flight request_id must fail immediately.
	mismatchErr := make(chan error, 1)
	go func() {
		_, err := s.handle(context.Background(), MDo, argsB)
		mismatchErr <- err
	}()
	select {
	case err := <-mismatchErr:
		if err == nil {
			close(releaseLeader)
			t.Fatal("conflicting in-flight request_id succeeded instead of failing")
		}
	case <-time.After(2 * time.Second):
		close(releaseLeader)
		t.Fatal("conflicting in-flight request_id blocked instead of failing immediately")
	}

	close(releaseLeader)
	if err := <-leaderOut; err != nil {
		t.Fatalf("leader failed: %v", err)
	}

	// Conflicting parameters on completed request_id must also fail.
	if _, err := s.handle(context.Background(), MDo, argsB); err == nil {
		t.Fatal("reused completed request_id with different args succeeded instead of failing")
	}

	// Whitespace-only request_id must be rejected.
	if _, err := s.handle(context.Background(), MDo, json.RawMessage(`{"name":"whatsapp_send","request_id":"   ","args":{}}`)); err == nil {
		t.Fatal("whitespace-only request_id was accepted")
	}
}

func TestServeRejectsStrictEnvelopeAndTypedNilConnector(t *testing.T) {
	conn := &stubActionConn{}
	s := &server{c: conn}

	badEnvelopes := []struct {
		name string
		raw  string
	}{
		{"duplicate request_id", `{"name":"whatsapp_send","request_id":"r1","request_id":"r2","args":{}}`},
		{"ascii uppercase shadowed request_id", `{"name":"whatsapp_send","REQUEST_ID":"r1","args":{}}`},
		{"unicode long-s shadowed request_id", `{"name":"whatsapp_send","reque` + "\u017f" + `t_id":"r1","args":{}}`},
		{"unicode long-s duplicate args", `{"name":"whatsapp_send","request_id":"r1","args":{"chat":"a"},"arg` + "\u017f" + `":{"chat":"b"}}`},
		{"trailing token", `{"name":"whatsapp_send","request_id":"r1","args":{}} {"extra":1}`},
		{"non-object null", `null`},
	}
	for _, tc := range badEnvelopes {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.handle(context.Background(), MDo, json.RawMessage(tc.raw)); err == nil {
				t.Errorf("%s: handle(MDo) accepted malformed envelope %s", tc.name, tc.raw)
			}
		})
	}

	// Typed-nil Connector returned by build must return an error, never panic.
	var typedNil *stubActionConn
	srv := &server{
		build: func(Init, connector.Secrets) (connector.Connector, error) {
			return typedNil, nil
		},
	}
	if _, err := srv.init(Init{}); err == nil {
		t.Fatal("expected error for typed-nil connector, got nil")
	} else if !strings.Contains(strings.ToLower(err.Error()), "nil") {
		t.Fatalf("unexpected error for typed-nil connector: %v", err)
	}
}
