package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func newTestRoutineApp(t *testing.T, rt http.RoundTripper) *app {
	t.Helper()
	ts := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", "http://127.0.0.1:1/token")
	ts.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResponse(`{"access_token":"SYNTH_AT_VALID","expires_in":3600}`), nil
	})}
	cli := newClient("http://127.0.0.1:1", ts)
	cli.http = &http.Client{Transport: rt}
	return &app{
		client:          cli,
		receipts:        newWriteStore(""),
		reminders:       newReminderStore(""),
		defaultTaskList: "@default",
		timezone:        "UTC",
		now:             time.Now,
	}
}

func jsonResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestCollectRoutineFactsCapsLongOuterDeadline(t *testing.T) {
	const routineCap = 10 * time.Second

	var (
		mu       sync.Mutex
		observed []time.Time
	)
	a := newTestRoutineApp(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		dl, ok := r.Context().Deadline()
		if !ok {
			t.Errorf("upstream request %s has no deadline", r.URL.Path)
		} else {
			mu.Lock()
			observed = append(observed, dl)
			mu.Unlock()
		}
		if r.URL.Path == "/users/@me/lists" {
			return jsonResponse(`{"items":[{"id":"list1","title":"Work"}]}`), nil
		}
		return jsonResponse(`{"items":[{"id":"t1","title":"Pay rent","status":"needsAction","due":"2026-11-29T00:00:00.000Z"}]}`), nil
	}))

	// Simulate a Hub RPC carrying a 60-second outer deadline.
	start := time.Now()
	outerCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	res, err := a.collectRoutineFacts(outerCtx, wire.RoutineFactsParams{
		Contribution: routineFactsID,
		Date:         "2026-11-29",
		Language:     "en",
	})
	if err != nil {
		t.Fatalf("collectRoutineFacts failed: %v", err)
	}
	if len(res.Facts) == 0 {
		t.Fatalf("expected non-empty routine facts, got %+v", res)
	}

	mu.Lock()
	deadlines := append([]time.Time(nil), observed...)
	mu.Unlock()
	if len(deadlines) < 2 {
		t.Fatalf("expected >= 2 upstream requests, got %d", len(deadlines))
	}
	maxAllowed := start.Add(routineCap + 2*time.Second)
	for i, dl := range deadlines {
		if dl.After(maxAllowed) {
			t.Fatalf("request %d deadline %v exceeded routine cap (start+%v = %v); outer 60s deadline bypassed 10s cap",
				i, dl.Sub(start), routineCap, maxAllowed.Sub(start))
		}
	}
}

func TestCollectRoutineFactsPreservesShorterOuterDeadline(t *testing.T) {
	var (
		mu       sync.Mutex
		observed []time.Time
	)
	a := newTestRoutineApp(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if dl, ok := r.Context().Deadline(); ok {
			mu.Lock()
			observed = append(observed, dl)
			mu.Unlock()
		}
		if r.URL.Path == "/users/@me/lists" {
			return jsonResponse(`{"items":[{"id":"list1","title":"Work"}]}`), nil
		}
		return jsonResponse(`{"items":[]}`), nil
	}))

	outerCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	outerDL, _ := outerCtx.Deadline()

	if _, err := a.collectRoutineFacts(outerCtx, wire.RoutineFactsParams{
		Contribution: routineFactsID,
		Date:         "2026-11-29",
		Language:     "en",
	}); err != nil {
		t.Fatalf("collectRoutineFacts failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(observed) == 0 {
		t.Fatal("expected upstream request")
	}
	for i, dl := range observed {
		if dl.After(outerDL) {
			t.Fatalf("request %d deadline %v exceeded shorter parent deadline %v", i, dl, outerDL)
		}
	}
}

func TestFetchOpenTasksReturnsEarlyOnCanceledContextWithWarmCache(t *testing.T) {
	var hits atomic.Int32
	a := newTestRoutineApp(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		return jsonResponse(`{"items":[]}`), nil
	}))
	a.mu.Lock()
	a.lists = []taskList{{ID: "list1", Title: "Work"}}
	a.listsAt = time.Now()
	a.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, _, err := a.fetchOpenTasksAcrossListsFor(ctx, a.snapshotClient(), true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("upstream received %d requests on pre-canceled context, want 0", got)
	}
}

func TestCollectRoutineFactsRapidDeadlineInvariant(t *testing.T) {
	const routineCap = 10 * time.Second

	rapid.Check(t, func(rt *rapid.T) {
		hasParent := rapid.Bool().Draw(rt, "hasParentDeadline")
		parentMillis := rapid.Int64Range(200, 300_000).Draw(rt, "parentMillis")

		var (
			mu  sync.Mutex
			dls []time.Time
		)
		a := newTestRoutineApp(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			dl, ok := r.Context().Deadline()
			if !ok {
				rt.Fatalf("request %s missing deadline", r.URL.Path)
			}
			mu.Lock()
			dls = append(dls, dl)
			mu.Unlock()
			if r.URL.Path == "/users/@me/lists" {
				return jsonResponse(`{"items":[{"id":"list1","title":"Work"}]}`), nil
			}
			return jsonResponse(`{"items":[]}`), nil
		}))

		parentCtx := context.Background()
		var parentDL time.Time
		if hasParent {
			var cancel context.CancelFunc
			parentCtx, cancel = context.WithTimeout(parentCtx, time.Duration(parentMillis)*time.Millisecond)
			defer cancel()
			parentDL, _ = parentCtx.Deadline()
		}

		before := time.Now()
		_, err := a.collectRoutineFacts(parentCtx, wire.RoutineFactsParams{
			Contribution: routineFactsID,
			Date:         "2026-11-29",
			Language:     "en",
		})
		after := time.Now()
		if err != nil {
			rt.Fatalf("collectRoutineFacts returned unexpected error: %v", err)
		}

		mu.Lock()
		got := append([]time.Time(nil), dls...)
		mu.Unlock()
		if len(got) == 0 {
			rt.Fatal("expected at least one upstream request")
		}
		capBound := after.Add(routineCap + 500*time.Millisecond)
		for _, dl := range got {
			if dl.After(capBound) {
				rt.Fatalf("effective deadline %v exceeded cap bound (before=%v, after=%v, parentMillis=%d)",
					dl.Sub(before), before, after, parentMillis)
			}
			if hasParent && dl.After(parentDL) {
				rt.Fatalf("effective deadline %v exceeded parent deadline %v", dl, parentDL)
			}
		}
	})
}
