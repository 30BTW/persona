package taskworkspace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

type tracedBoardPort struct {
	*revisionedTodoPort
	mu      sync.Mutex
	events  []string
	onBoard func(context.Context)
}

func (p *tracedBoardPort) record(event string) {
	p.mu.Lock()
	p.events = append(p.events, event)
	p.mu.Unlock()
}

func (p *tracedBoardPort) reset() {
	p.mu.Lock()
	p.events = nil
	p.mu.Unlock()
}

func (p *tracedBoardPort) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

func (p *tracedBoardPort) WorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	if p.onBoard != nil {
		p.onBoard(ctx)
	}
	return p.revisionedTodoPort.WorkspaceBoard(ctx, query)
}

func (p *tracedBoardPort) TraceBoardPhase(ctx context.Context, phase string) (context.Context, func(int)) {
	p.record("phase:" + phase)
	return ctx, func(int) {}
}

func (p *tracedBoardPort) TraceBoardLookup(ctx context.Context) (context.Context, func(string)) {
	return ctx, func(outcome string) {
		p.record("lookup:" + outcome)
	}
}

func (p *tracedBoardPort) TraceBoardLock(_ context.Context, target string) func() {
	p.record("lock:" + target)
	return func() {}
}

func TestBoardHandlerTracesRevisionReadEncodeAndLock(t *testing.T) {
	board := &modapi.WorkspaceBoard{}
	board.Counts.OpenTotal = 3
	rev := "rev-1"

	port := &tracedBoardPort{
		revisionedTodoPort: &revisionedTodoPort{
			testTodoPort: &testTodoPort{
				board: func(modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
					return board, nil
				},
			},
			revision: func(q modapi.WorkspaceBoardQuery) (string, error) {
				if q.StaleAfter != 0 {
					return "", nil
				}
				return rev, nil
			},
		},
	}
	port.onBoard = func(context.Context) { port.record("board:read") }

	cache := &boardEncodingCache{}
	handler := boardHandlerWithCache(port, func(string, ...any) {}, cache)

	doGet := func(rawQuery, inm string) *httptest.ResponseRecorder {
		target := modapi.TaskWorkspacePath + "/board"
		if rawQuery != "" {
			target += "?" + rawQuery
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Cold 200: traces pre-build revision, board read, encode + board_cache lock, post-build revision + record lock.
	first := doGet("", "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag == "" {
		t.Fatalf("cold 200 = (%d, tag=%q)", first.Code, tag)
	}
	gotCold := port.snapshot()
	for _, want := range []string{"phase:" + modapi.BoardPhaseRevision, "board:read", "phase:" + modapi.BoardPhaseEncode, "lock:board_cache"} {
		if !slices.Contains(gotCold, want) {
			t.Errorf("cold 200 missing %q in %v", want, gotCold)
		}
	}

	// 2. Early 304: traces revision, board_cache lock, and lookup hit; skips board read and encode completely.
	port.reset()
	early := doGet("", tag)
	if early.Code != http.StatusNotModified || early.Header().Get("ETag") != tag {
		t.Fatalf("early 304 = (%d, tag=%q)", early.Code, early.Header().Get("ETag"))
	}
	gotEarly := port.snapshot()
	wantEarly := []string{"phase:" + modapi.BoardPhaseRevision, "lock:board_cache", "lookup:" + modapi.BoardLookupHit}
	if !slices.Equal(gotEarly, wantEarly) {
		t.Fatalf("early 304 events = %v, want %v", gotEarly, wantEarly)
	}

	// 3. Fallback 304 (stale=true skips revision shortcut): hits board encoding cache under encode + board_cache lock.
	port.reset()
	fallback := doGet("stale=true", tag)
	if fallback.Code != http.StatusNotModified {
		t.Fatalf("fallback 304 status = %d, want 304", fallback.Code)
	}
	gotFallback := port.snapshot()
	for _, want := range []string{"phase:" + modapi.BoardPhaseRevision, "board:read", "phase:" + modapi.BoardPhaseEncode, "lock:board_cache"} {
		if !slices.Contains(gotFallback, want) {
			t.Errorf("fallback 304 missing %q in %v", want, gotFallback)
		}
	}
}
