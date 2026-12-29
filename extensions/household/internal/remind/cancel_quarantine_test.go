package remind

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

type cancelAwareAPI struct {
	scopes         map[string]bool
	cancel         context.CancelFunc
	cancelOnCreate int // 1-based CreateTodo call that cancels ctx while in flight; 0 for none
	cancelOnNotify bool

	notifyCalls int
	createCalls int
	doneCalls   int
	created     []string
	nextID      int
}

func (a *cancelAwareAPI) Can(scope string) bool { return a.scopes[scope] }

func (a *cancelAwareAPI) Notify(ctx context.Context, _ Notice) error {
	a.notifyCalls++
	if a.cancelOnNotify && a.cancel != nil {
		a.cancel()
		return ctx.Err()
	}
	return ctx.Err()
}

func (a *cancelAwareAPI) CreateTodo(ctx context.Context, t Todo) (string, error) {
	a.createCalls++
	if a.cancelOnCreate == a.createCalls && a.cancel != nil {
		a.cancel()
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	a.nextID++
	a.created = append(a.created, t.Title)
	return fmt.Sprintf("todo-%d", a.nextID), nil
}

func (a *cancelAwareAPI) DoneTodo(ctx context.Context, _ string) error {
	a.doneCalls++
	return ctx.Err()
}

// TestRunCanceledContextDoesNotQuarantineUnsentAlerts reproduces both
// production cancellation paths:
// 1. Pre-canceled context (or cancellation during Notify) must dispatch zero
//    CreateTodo/DoneTodo calls and quarantine zero alerts.
// 2. Mid-batch cancellation during alert K quarantines only the in-flight
//    alert K and never dispatches or quarantines subsequent alerts K+1..N.
func TestRunCanceledContextDoesNotQuarantineUnsentAlerts(t *testing.T) {
	t.Run("pre_canceled_ctx_quarantines_nothing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		api := &cancelAwareAPI{scopes: map[string]bool{ScopeNotify: true, ScopeTodos: true}}
		path := filepath.Join(t.TempDir(), "remind.json")
		r := &Reminder{Hub: api, Path: path, Config: Config{Mode: "both", At: "00:00"}}

		err := r.Run(ctx, manyOutHome(5), at(9, 0), cst)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
		if api.notifyCalls != 0 || api.createCalls != 0 {
			t.Fatalf("calls under canceled ctx: notify=%d create=%d, want 0/0", api.notifyCalls, api.createCalls)
		}
		st := readState(path)
		if len(st.Quarantined) != 0 {
			t.Fatalf("quarantined %d never-sent alerts: %+v", len(st.Quarantined), st.Quarantined)
		}
	})

	t.Run("mid_batch_cancel_only_quarantines_inflight_alert", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		api := &cancelAwareAPI{
			scopes:         map[string]bool{ScopeTodos: true},
			cancel:         cancel,
			cancelOnCreate: 2, // alert #1 succeeds, alert #2 cancels in flight, #3..#5 never sent
		}
		path := filepath.Join(t.TempDir(), "remind.json")
		r := &Reminder{Hub: api, Path: path, Config: Config{Mode: "todos"}}
		home := manyOutHome(5)

		err := r.Run(ctx, home, at(9, 0), cst)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
		if api.createCalls != 2 {
			t.Fatalf("CreateTodo calls = %d, want 2 (must stop after cancellation)", api.createCalls)
		}
		st := readState(path)
		if len(st.Todos) != 1 || st.Todos["item:i-000"] != "todo-1" {
			t.Fatalf("saved todos = %+v, want only item:i-000", st.Todos)
		}
		if len(st.Quarantined) != 1 || !st.Quarantined["item:i-001"] {
			t.Fatalf("quarantined = %+v, want only in-flight item:i-001", st.Quarantined)
		}

		// A fresh follow-up run creates the remaining 3 unsent alerts without touching quarantined item:i-001.
		api.cancelOnCreate = 0
		if err := r.Run(context.Background(), home, at(9, 10), cst); err != nil {
			t.Fatalf("follow-up Run error: %v", err)
		}
		if api.createCalls != 5 {
			t.Fatalf("total CreateTodo calls = %d, want 5 (2 + 3 unsent)", api.createCalls)
		}
		st2 := readState(path)
		if len(st2.Todos) != 4 || len(st2.Quarantined) != 1 {
			t.Fatalf("after recovery todos=%d quarantined=%d, want 4/1", len(st2.Todos), len(st2.Quarantined))
		}
	})

	t.Run("canceled_during_notify_skips_todos_and_done", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		api := &cancelAwareAPI{
			scopes:         map[string]bool{ScopeNotify: true, ScopeTodos: true},
			cancel:         cancel,
			cancelOnNotify: true,
		}
		path := filepath.Join(t.TempDir(), "remind.json")
		if err := writeState(path, state{Todos: map[string]string{"item:stale": "todo-old"}}); err != nil {
			t.Fatal(err)
		}
		r := &Reminder{Hub: api, Path: path, Config: Config{Mode: "both", At: "00:00"}}

		err := r.Run(ctx, manyOutHome(3), at(9, 0), cst)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
		if api.createCalls != 0 || api.doneCalls != 0 {
			t.Fatalf("expected 0 create/done calls after notify cancel, got create=%d done=%d", api.createCalls, api.doneCalls)
		}
		st := readState(path)
		if len(st.Quarantined) != 0 {
			t.Fatalf("quarantined = %+v, want empty", st.Quarantined)
		}
		if st.Todos["item:stale"] != "todo-old" {
			t.Fatalf("stale todo entry should remain pending after cancel: %+v", st.Todos)
		}
	})
}

type trackingBody struct {
	io.Reader
	closed bool
}

func (b *trackingBody) Close() error {
	b.closed = true
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHubCallClosesBodyOnDoErrorAndRejectsOversizedSuccessBody(t *testing.T) {
	t.Run("closes_non_nil_body_on_do_error", func(t *testing.T) {
		body := &trackingBody{Reader: strings.NewReader("redirect body")}
		hub := NewHub("http://example.invalid", testToken, allScopes)
		hub.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"http://example.invalid/next"}},
					Body:       body,
				}, nil
			}),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirect blocked")
			},
		}
		if err := hub.Notify(context.Background(), Notice{Title: "t", Body: "b"}); err == nil {
			t.Fatal("expected error from blocked redirect")
		}
		if !body.closed {
			t.Fatal("Hub.call leaked non-nil resp.Body returned alongside Do error")
		}
	})

	t.Run("rejects_oversized_2xx_response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			// Valid JSON padded past 1 MiB so LimitReader(1<<20) silently succeeds without an explicit size check.
			_, _ = w.Write([]byte(`{"item":{"id":"todo-1"}}`))
			_, _ = w.Write(bytes.Repeat([]byte(" "), (1<<20)+16))
		}))
		defer srv.Close()

		hub := NewHub(srv.URL, testToken, allScopes)
		var out createTodoReply
		err := hub.call(context.Background(), ScopeTodos, http.MethodPost, personalTodoItemsPath, map[string]string{}, &out)
		if err == nil {
			t.Fatal("Hub.call accepted oversized >1 MiB 2xx response")
		}
	})
}

// TestCancelQuarantineInvariantProperty verifies across arbitrary alert counts
// and cancellation points that:
// - Alerts before the cancellation point are saved in st.Todos.
// - At most the single in-flight alert at cancelIndex is quarantined (0 if pre-canceled).
// - No alert strictly after cancelIndex is ever dispatched or quarantined.
func TestCancelQuarantineInvariantProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nAlerts := rapid.IntRange(1, 15).Draw(rt, "nAlerts")
		// cancelAt == 0 means canceled before Run; 1..nAlerts means canceled during that 1-based CreateTodo.
		cancelAt := rapid.IntRange(0, nAlerts).Draw(rt, "cancelAt")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if cancelAt == 0 {
			cancel()
		}

		api := &cancelAwareAPI{
			scopes:         map[string]bool{ScopeTodos: true},
			cancel:         cancel,
			cancelOnCreate: cancelAt,
		}
		path := filepath.Join(t.TempDir(), "remind.json")
		r := &Reminder{Hub: api, Path: path, Config: Config{Mode: "todos"}}
		home := manyOutHome(nAlerts)

		err := r.Run(ctx, home, at(9, 0), cst)
		if !errors.Is(err, context.Canceled) {
			rt.Fatalf("expected context.Canceled, got %v", err)
		}

		st := readState(path)
		if api.createCalls != cancelAt {
			rt.Fatalf("createCalls = %d, want %d (nAlerts=%d)", api.createCalls, cancelAt, nAlerts)
		}
		if cancelAt == 0 {
			if len(st.Todos) != 0 || len(st.Quarantined) != 0 {
				rt.Fatalf("pre-canceled run wrote todos=%d quarantined=%d, want 0/0", len(st.Todos), len(st.Quarantined))
			}
			return
		}
		wantTodos := cancelAt - 1
		if len(st.Todos) != wantTodos {
			rt.Fatalf("todos = %d, want %d", len(st.Todos), wantTodos)
		}
		if len(st.Quarantined) != 1 {
			rt.Fatalf("quarantined = %d, want exactly 1 (only the in-flight alert)", len(st.Quarantined))
		}
		wantQuarantinedKey := fmt.Sprintf("item:i-%03d", cancelAt-1)
		if !st.Quarantined[wantQuarantinedKey] {
			rt.Fatalf("quarantined = %+v, want only %s", st.Quarantined, wantQuarantinedKey)
		}
	})
}
