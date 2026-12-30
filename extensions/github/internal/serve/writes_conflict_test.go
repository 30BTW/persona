package serve

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestActionsDoAndRecallDoRejectMismatchedRequestIDAndBlankID(t *testing.T) {
	t.Run("actions_do", func(t *testing.T) {
		var doCalls atomic.Int32
		f := &countingActionsFake{
			doFn: func(_ context.Context, name string, _ json.RawMessage) (connector.WriteResult, error) {
				doCalls.Add(1)
				return connector.WriteResult{Text: "ran " + name, MessageRef: "9001"}, nil
			},
		}
		s := &server{c: f}

		if _, err := call(t, s, MDo, `{"request_id":"  \t ","name":"github_comment","args":{"repo":"o/r","number":12,"body":"hi"}}`); err == nil {
			t.Fatal("actions.do accepted whitespace-only request_id")
		}

		first, err := call(t, s, MDo, `{"request_id":"req-1","name":"github_comment","args":{"repo":"o/r","number":12,"body":"hi"}}`)
		if err != nil {
			t.Fatalf("first actions.do: %v", err)
		}

		// Canonical-equivalent JSON must replay without invoking Do again.
		replayed, err := call(t, s, MDo, `{"request_id":"req-1","name":"github_comment","args":{"body":"hi","number":12,"repo":"o/r"}}`)
		if err != nil || replayed != first {
			t.Fatalf("canonical replay: got (%+v, %v), want (%+v, nil)", replayed, err, first)
		}

		// Reusing request_id with different args or action must return conflict.
		for _, raw := range []string{
			`{"request_id":"req-1","name":"github_comment","args":{"repo":"o/r","number":12,"body":"different"}}`,
			`{"request_id":"req-1","name":"github_review","args":{"repo":"o/r","number":12,"event":"APPROVE"}}`,
		} {
			_, err := call(t, s, MDo, raw)
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != "conflict" {
				t.Fatalf("mismatched reuse %s: err=%v, want *ext.Error code=conflict", raw, err)
			}
		}
		if got := doCalls.Load(); got != 1 {
			t.Fatalf("Do called %d times, want 1", got)
		}
	})

	t.Run("recall_do", func(t *testing.T) {
		f := &catalogRecallFake{}
		s := &server{c: f}

		if _, err := call(t, s, MRecallDo, `{"request_id":"   ","action":"github_comment","message_ref":"9001"}`); err == nil {
			t.Fatal("recall.do accepted whitespace-only request_id")
		}

		if _, err := call(t, s, MRecallDo, `{"request_id":"rec-1","action":"github_comment","message_ref":"9001","target":{"ref":"o/r#1"}}`); err != nil {
			t.Fatalf("first recall.do: %v", err)
		}
		_, err := call(t, s, MRecallDo, `{"request_id":"rec-1","action":"github_comment","message_ref":"9002","target":{"ref":"o/r#1"}}`)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "conflict" {
			t.Fatalf("mismatched recall reuse: err=%v, want *ext.Error code=conflict", err)
		}
		if f.recallCalls != 1 {
			t.Fatalf("recall called %d times, want 1", f.recallCalls)
		}
	})
}

func TestWritesPanicCleansRunningAndWakesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var w writes[CallResult]
		entered := make(chan struct{})
		triggerPanic := make(chan struct{})

		firstDone := make(chan bool, 1)
		go func() {
			panicked := false
			defer func() {
				if recover() != nil {
					panicked = true
				}
				firstDone <- panicked
			}()
			_, _ = w.doContext(context.Background(), "panic-1", func() (CallResult, error) {
				close(entered)
				<-triggerPanic
				panic("boom")
			})
		}()
		<-entered

		waiterResult := make(chan error, 1)
		go func() {
			_, err := w.doContext(context.Background(), "panic-1", func() (CallResult, error) {
				return CallResult{Text: "unexpected"}, nil
			})
			waiterResult <- err
		}()
		// Wait until the waiter is parked on the leader's done channel before releasing the panic,
		// so cleanup cannot finish first and let the waiter become the new leader.
		synctest.Wait()

		close(triggerPanic)
		if !<-firstDone {
			t.Fatal("expected first caller panic to propagate")
		}
		if err := <-waiterResult; err == nil {
			t.Fatal("waiter received nil error after leader panicked")
		}

		// After panic cleanup, the same request_id must be usable again.
		res, err := w.doContext(context.Background(), "panic-1", func() (CallResult, error) {
			return CallResult{Text: "ok"}, nil
		})
		if err != nil || res.Text != "ok" {
			t.Fatalf("subsequent call after panic: res=%+v err=%v", res, err)
		}
	})
}

type countingActionsFake struct {
	catalogRecallFake
	doFn func(ctx context.Context, name string, args json.RawMessage) (connector.WriteResult, error)
}

func (f *countingActionsFake) Do(ctx context.Context, name string, args json.RawMessage) (connector.WriteResult, error) {
	return f.doFn(ctx, name, args)
}

var _ wire.ConnectorRecallDoResult
