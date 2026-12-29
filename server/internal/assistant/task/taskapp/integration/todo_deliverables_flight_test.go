package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type deliverableFlightHub struct {
	inboxHub
	onItems func(ctx context.Context, sid string) ([]proto.Item, error)
}

func (h *deliverableFlightHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems && h.onItems != nil {
		var req struct {
			SessionID string `json:"session_id"`
		}
		if raw, err := json.Marshal(p.Params); err == nil {
			_ = json.Unmarshal(raw, &req)
		}
		items, err := h.onItems(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"items": items})
	}
	return h.inboxHub.DeviceCall(ctx, p)
}

func newDeliverableFlightService(t *testing.T, hub *deliverableFlightHub) (*assistant.Service, string) {
	t.Helper()
	now := time.Now().UTC()
	todoID := "todo_deliv_flight"
	store := newLarkGrantStore()
	store.todos[todoID] = db.TodoRow{
		ID:        todoID,
		Title:     "Generate report",
		CreatedAt: now.Add(-time.Hour),
		UpdatedAt: now.Add(-time.Minute),
	}
	store.agents = []db.TodoAgentRow{{
		TodoID:    todoID,
		MachineID: "box",
		SessionID: "agent-1",
		LinkedAt:  now.Add(-30 * time.Minute),
	}}
	svc := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
	})
	return svc, todoID
}

func closedDeliverableItems(now time.Time, text string) []proto.Item {
	at := now.Add(-time.Second)
	return []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "Prepare the report", TS: at},
		{Role: "assistant", Kind: proto.KindText, Text: text, TS: at},
		{ID: "end", Kind: "turn_duration", TS: at},
	}
}

func deliverablesHTTPGet(ctx context.Context, svc *assistant.Service, todoID string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/todos/"+todoID+"/deliverables", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	return w
}

func TestTodoDeliverablesRouteCoalescesSameUpdatedAt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		started := make(chan struct{})
		release := make(chan struct{})
		var rpcCalls atomic.Int32

		h := &deliverableFlightHub{
			onItems: func(ctx context.Context, _ string) ([]proto.Item, error) {
				if rpcCalls.Add(1) == 1 {
					close(started)
				}
				select {
				case <-release:
					return closedDeliverableItems(now, "file: /tmp/report.html"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}
		svc, todoID := newDeliverableFlightService(t, h)

		const callers = 3
		recs := make([]*httptest.ResponseRecorder, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				recs[idx] = deliverablesHTTPGet(t.Context(), svc, todoID)
			}(i)
		}

		<-started
		synctest.Wait()
		close(release)
		wg.Wait()

		if got := rpcCalls.Load(); got != 1 {
			t.Fatalf("DeviceSessionItems RPCs = %d, want 1", got)
		}
		for i, w := range recs {
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/tmp/report.html") {
				t.Fatalf("caller %d: %d %s", i, w.Code, w.Body.String())
			}
		}
	})
}

func TestTodoDeliverablesRouteDifferentUpdatedAtRunsIndependentlyAndPreserves409(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		firstEntered := make(chan struct{})
		secondEntered := make(chan struct{})
		release := make(chan struct{})
		var rpcCalls atomic.Int32

		h := &deliverableFlightHub{
			onItems: func(ctx context.Context, _ string) ([]proto.Item, error) {
				switch rpcCalls.Add(1) {
				case 1:
					close(firstEntered)
				case 2:
					close(secondEntered)
				}
				select {
				case <-release:
					return closedDeliverableItems(now, "file: /tmp/report-v2.html"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}
		svc, todoID := newDeliverableFlightService(t, h)

		// Request 1 starts on the initial updatedAt snapshot and blocks in node RPC.
		r1Done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r1Done <- deliverablesHTTPGet(t.Context(), svc, todoID)
		}()
		<-firstEntered

		// Mutate the task while request 1 is in flight, advancing updatedAt.
		code, raw := resumeHTTPJSON(t, svc, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"notes": "updated notes"})
		if code != http.StatusOK {
			t.Fatalf("PATCH todo: %d %s", code, raw)
		}

		// Request 2 sees the new updatedAt and must run an independent RPC (not coalesce with request 1).
		r2Done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r2Done <- deliverablesHTTPGet(t.Context(), svc, todoID)
		}()
		<-secondEntered

		close(release)
		w1, w2 := <-r1Done, <-r2Done

		if got := rpcCalls.Load(); got != 2 {
			t.Fatalf("DeviceSessionItems RPCs = %d, want 2", got)
		}
		if w1.Code != http.StatusConflict {
			t.Fatalf("stale snapshot request got %d %s, want 409 Conflict", w1.Code, w1.Body.String())
		}
		if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), "/tmp/report-v2.html") {
			t.Fatalf("fresh snapshot request got %d %s, want 200 with deliverable", w2.Code, w2.Body.String())
		}
	})
}

func TestTodoDeliverablesRouteOneCancelledCallerDoesNotBreakLiveWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		started := make(chan struct{})
		release := make(chan struct{})
		var rpcCalls atomic.Int32
		var rpcCanceled atomic.Bool

		h := &deliverableFlightHub{
			onItems: func(ctx context.Context, _ string) ([]proto.Item, error) {
				if rpcCalls.Add(1) == 1 {
					close(started)
				}
				select {
				case <-release:
					return closedDeliverableItems(now, "file: /tmp/survivor.html"), nil
				case <-ctx.Done():
					rpcCanceled.Store(true)
					return nil, ctx.Err()
				}
			},
		}
		svc, todoID := newDeliverableFlightService(t, h)

		ctx1, cancel1 := context.WithCancel(t.Context())
		defer cancel1()

		r1Done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r1Done <- deliverablesHTTPGet(ctx1, svc, todoID)
		}()
		<-started

		r2Done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r2Done <- deliverablesHTTPGet(t.Context(), svc, todoID)
		}()
		// Wait until caller 2 has joined the shared flight before cancelling caller 1.
		synctest.Wait()
		cancel1()
		<-r1Done

		close(release)
		w2 := <-r2Done
		if rpcCanceled.Load() {
			t.Fatal("cancelling caller 1 aborted the shared node RPC while caller 2 was still waiting")
		}
		if got := rpcCalls.Load(); got != 1 {
			t.Fatalf("DeviceSessionItems RPCs = %d, want 1", got)
		}
		if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), "/tmp/survivor.html") {
			t.Fatalf("live caller 2 got %d %s, want 200 with deliverable", w2.Code, w2.Body.String())
		}
	})
}
