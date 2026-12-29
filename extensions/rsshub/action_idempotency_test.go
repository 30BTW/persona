package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func rsshubActionEnvelope(t *testing.T, name, reqID string, args map[string]any) json.RawMessage {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	env, err := json.Marshal(map[string]any{
		"name":       name,
		"request_id": reqID,
		"args":       json.RawMessage(rawArgs),
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestUnsubscribeIdempotentReplayAfterCompletion(t *testing.T) {
	a := newApp(t.Logf)
	f, added, err := a.feeds().add("/example/feed", "Example", "dev", a.now())
	if err != nil || !added {
		t.Fatalf("seed feed failed: added=%v err=%v", added, err)
	}

	env := rsshubActionEnvelope(t, actUnsubscribe, "unsub-req-1", map[string]any{"feed_id": f.ID})
	first, err := a.connector(t.Context(), "actions.do", env)
	if err != nil {
		t.Fatalf("first unsubscribe failed: %v", err)
	}
	firstMap, _ := first.(map[string]any)
	firstText, _ := firstMap["text"].(string)
	if !strings.Contains(firstText, "取消订阅") {
		t.Fatalf("unexpected first unsubscribe text: %q", firstText)
	}

	// Retrying the same request_id + feed_id after the feed has already been removed
	// must replay the original success receipt instead of failing with missing feed.
	replay, err := a.connector(t.Context(), "actions.do", env)
	if err != nil {
		t.Fatalf("idempotent replay of completed unsubscribe failed: %v", err)
	}
	replayMap, _ := replay.(map[string]any)
	if got, _ := replayMap["text"].(string); got != firstText {
		t.Fatalf("replay text = %q, want %q", got, firstText)
	}

	// Reusing the same request_id with a different feed_id must still be rejected.
	mismatch := rsshubActionEnvelope(t, actUnsubscribe, "unsub-req-1", map[string]any{"feed_id": "f00000000"})
	if _, err := a.connector(t.Context(), "actions.do", mismatch); err == nil {
		t.Fatalf("expected mismatch error when reusing request_id with different feed_id")
	}
}

func TestSubscribeDetachedFromLeaderCancel(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	var reqCanceled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			reqCanceled.Store(true)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>Feed</title><item><title>Hello</title><guid>g1</guid></item></channel></rss>`))
	}))
	defer srv.Close()

	a := newApp(t.Logf)
	a.client = srv.Client()
	a.configure(config{InstanceURL: srv.URL}, "")

	waitAttached := make(chan struct{}, 1)
	a.onActionWait = func() {
		select {
		case waitAttached <- struct{}{}:
		default:
		}
	}

	env := rsshubActionEnvelope(t, actSubscribe, "sub-detach-1", map[string]any{"route": "/detach/feed"})
	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()

	type res struct {
		out any
		err error
	}
	leaderCh := make(chan res, 1)
	go func() {
		out, err := a.connector(leaderCtx, "actions.do", env)
		leaderCh <- res{out, err}
	}()

	<-started

	waiterCh := make(chan res, 1)
	go func() {
		out, err := a.connector(t.Context(), "actions.do", env)
		waiterCh <- res{out, err}
	}()

	<-waitAttached

	cancelLeader()
	lr := <-leaderCh
	if !errors.Is(lr.err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", lr.err)
	}

	close(release)

	wr := <-waiterCh
	if wr.err != nil {
		t.Fatalf("waiter failed after leader cancel: %v", wr.err)
	}
	if reqCanceled.Load() {
		t.Fatalf("upstream subscribe request was canceled by leader cancellation")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream subscribe calls = %d, want 1", got)
	}
	if _, ok := a.feeds().bySource("/detach/feed"); !ok {
		t.Fatalf("expected feed to be subscribed after detached leader cancel")
	}
}

func TestActionReceiptFIFOEvictionPreservesRecentReceipts(t *testing.T) {
	a := newApp(t.Logf)
	const total = maxActionReceipts + 5

	var runs atomic.Int32
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("req-%04d", i)
		w := write{
			name:   actMarkRead,
			params: fmt.Sprintf(`{"n":%d}`, i),
			run: func(context.Context) (string, error) {
				runs.Add(1)
				return fmt.Sprintf("done-%d", i), nil
			},
		}
		if _, err := a.do(t.Context(), id, w); err != nil {
			t.Fatalf("do(%s): %v", id, err)
		}
	}

	// Receipt at the exact old mass-clear boundary (index 500) and the oldest kept
	// receipt in the 500-slot FIFO window (index 5) must both still replay.
	for _, idx := range []int{total - maxActionReceipts, maxActionReceipts, total - 1} {
		id := fmt.Sprintf("req-%04d", idx)
		replayed, err := a.do(t.Context(), id, write{
			name:   actMarkRead,
			params: fmt.Sprintf(`{"n":%d}`, idx),
			run: func(context.Context) (string, error) {
				runs.Add(1)
				return "unexpected-rerun", nil
			},
		})
		if err != nil {
			t.Fatalf("replay idx %d: %v", idx, err)
		}
		gotMap, _ := replayed.(map[string]any)
		if got, _ := gotMap["text"].(string); got != fmt.Sprintf("done-%d", idx) {
			t.Fatalf("receipt idx %d text = %q, want done-%d", idx, got, idx)
		}
	}
	if got := runs.Load(); got != total {
		t.Fatalf("recent receipt in FIFO window was evicted: runs = %d, want %d", got, total)
	}
}

func TestActionDoPanicDoesNotDeadlockWaiters(t *testing.T) {
	a := newApp(t.Logf)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	waitAttached := make(chan struct{}, 1)
	a.onActionWait = func() {
		select {
		case waitAttached <- struct{}{}:
		default:
		}
	}

	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _ = a.do(t.Context(), "panic-req-1", write{
			name:   actSubscribe,
			params: `{"route":"/panic"}`,
			run: func(context.Context) (string, error) {
				started <- struct{}{}
				<-release
				panic("synthetic action panic")
			},
		})
	}()

	<-started

	waiterErr := make(chan error, 1)
	go func() {
		_, err := a.do(t.Context(), "panic-req-1", write{
			name:   actSubscribe,
			params: `{"route":"/panic"}`,
			run:    func(context.Context) (string, error) { return "nope", nil },
		})
		waiterErr <- err
	}()

	<-waitAttached
	close(release)

	if rec := <-panicked; rec == nil {
		t.Fatal("expected live leader panic to propagate")
	}
	if err := <-waiterErr; err == nil {
		t.Fatal("expected coalesced waiter to receive non-nil error after leader panic")
	}

	out, err := a.do(t.Context(), "panic-req-1", write{
		name:   actSubscribe,
		params: `{"route":"/panic"}`,
		run:    func(context.Context) (string, error) { return "recovered-ok", nil },
	})
	if err != nil {
		t.Fatalf("retry after panic failed: %v", err)
	}
	if got, _ := out.(map[string]any)["text"].(string); got != "recovered-ok" {
		t.Fatalf("retry text = %q, want recovered-ok", got)
	}
}

func TestActionReceiptStateMachineProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		leaderCancel := rapid.Bool().Draw(rt, "leaderCancel")
		withWaiter := rapid.Bool().Draw(rt, "withWaiter")
		waiterCancel := withWaiter && rapid.Bool().Draw(rt, "waiterCancel")
		outcome := rapid.SampledFrom([]string{"ok", "err", "panic"}).Draw(rt, "outcome")

		a := newApp(nil)
		waitAttached := make(chan struct{}, 1)
		a.onActionWait = func() {
			select {
			case waitAttached <- struct{}{}:
			default:
			}
		}

		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var execs atomic.Int32

		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()

		type callResult struct {
			text     string
			err      error
			panicked bool
		}
		leaderCh := make(chan callResult, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					leaderCh <- callResult{panicked: true}
				}
			}()
			out, err := a.do(leaderCtx, "prop-1", write{
				name:   actSubscribe,
				params: `{"route":"/prop"}`,
				run: func(context.Context) (string, error) {
					execs.Add(1)
					select {
					case started <- struct{}{}:
					default:
					}
					<-release
					switch outcome {
					case "ok":
						return "ok-result", nil
					case "err":
						return "", errors.New("boom")
					default:
						panic("boom-panic")
					}
				},
			})
			txt := ""
			if m, ok := out.(map[string]any); ok {
				txt, _ = m["text"].(string)
			}
			leaderCh <- callResult{text: txt, err: err}
		}()

		<-started

		var waiterCh chan callResult
		var cancelWaiter context.CancelFunc
		if withWaiter {
			var waiterCtx context.Context
			waiterCtx, cancelWaiter = context.WithCancel(t.Context())
			defer cancelWaiter()
			waiterCh = make(chan callResult, 1)
			go func() {
				out, err := a.do(waiterCtx, "prop-1", write{
					name:   actSubscribe,
					params: `{"route":"/prop"}`,
					run: func(context.Context) (string, error) {
						execs.Add(1)
						return "should-not-run", nil
					},
				})
				txt := ""
				if m, ok := out.(map[string]any); ok {
					txt, _ = m["text"].(string)
				}
				waiterCh <- callResult{text: txt, err: err}
			}()
			<-waitAttached
		}

		if leaderCancel {
			cancelLeader()
			lr := <-leaderCh
			if lr.panicked || !errors.Is(lr.err, context.Canceled) {
				rt.Fatalf("canceled leader got %+v, want context.Canceled", lr)
			}
		}
		if waiterCancel {
			cancelWaiter()
			wr := <-waiterCh
			if !errors.Is(wr.err, context.Canceled) {
				rt.Fatalf("canceled waiter got %+v, want context.Canceled", wr)
			}
		}

		close(release)

		if !leaderCancel {
			lr := <-leaderCh
			switch outcome {
			case "ok":
				if lr.panicked || lr.err != nil || lr.text != "ok-result" {
					rt.Fatalf("live leader ok got %+v", lr)
				}
			case "err":
				if lr.panicked || lr.err == nil {
					rt.Fatalf("live leader err got %+v", lr)
				}
			case "panic":
				if !lr.panicked {
					rt.Fatalf("live leader panic did not propagate")
				}
			}
		}
		if withWaiter && !waiterCancel {
			wr := <-waiterCh
			switch outcome {
			case "ok":
				if wr.err != nil || wr.text != "ok-result" {
					rt.Fatalf("live waiter ok got %+v", wr)
				}
			case "err", "panic":
				if wr.err == nil {
					rt.Fatalf("live waiter %s got nil error", outcome)
				}
			}
		}

		if outcome == "ok" {
			out, err := a.do(t.Context(), "prop-1", write{
				name:   actSubscribe,
				params: `{"route":"/prop"}`,
				run: func(context.Context) (string, error) {
					execs.Add(1)
					return "should-not-run", nil
				},
			})
			if err != nil {
				rt.Fatalf("post-ok replay failed: %v", err)
			}
			if got, _ := out.(map[string]any)["text"].(string); got != "ok-result" {
				rt.Fatalf("post-ok replay text = %q, want ok-result", got)
			}
			if got := execs.Load(); got != 1 {
				rt.Fatalf("execs = %d, want 1", got)
			}
		}
	})
}
