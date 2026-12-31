package todolist_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/telemetry"
)

func TestServeAndProjectionEmitCausalTracePhasesAndLocks(t *testing.T) {
	ring := causaltrace.NewRing(64)
	version := projectionVersion("v1")
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version {
		return todolist.NewVersion(1, 1, 1, "")
	})

	// 1. Source.Serve cold 200 + warm 304 under bus/http.request span.
	var replies todolist.FlightCache[string]
	serve := func(inm string) (*httptest.ResponseRecorder, []causaltrace.Span, string) {
		reqCtx, endReq := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_todos_serve")
		tc, _ := causaltrace.FromContext(reqCtx)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil).WithContext(reqCtx)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		source.Serve(rec, req, "full", true, replies.Stats(), func(string, ...any) {},
			func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) {
				return replies.Begin(ctx, "all")
			},
			func(w http.ResponseWriter, ctx context.Context) {
				cctx, endCollect := telemetry.ListPhase(ctx, telemetry.ListTodos, telemetry.PhaseCollect)
				telemetry.ListLock(cctx, "", "todo_book")()
				endCollect(2)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"todos":[{"id":"1"},{"id":"2"}]}`))
			},
		)
		endReq(nil, "")
		spans, _ := ring.Query(tc.TraceID(), 32)
		return rec, spans, tc.SpanID()
	}

	first, firstSpans, firstRootID := serve("")
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" {
		t.Fatalf("cold 200 = (%d, etag=%q)", first.Code, etag)
	}
	assertCausalMethods(t, firstSpans, firstRootID, telemetry.ListTodos, map[string]int{
		"list.lookup":  1,
		"list.build":   1,
		"list.collect": 1,
		"list.lock":    2, // reply_cache + todo_book
	})

	second, secondSpans, secondRootID := serve(etag)
	if second.Code != http.StatusNotModified {
		t.Fatalf("warm 304 status = %d, want 304", second.Code)
	}
	assertCausalMethods(t, secondSpans, secondRootID, telemetry.ListTodos, map[string]int{
		"list.lookup": 1,
		"list.lock":   1, // reply_cache
	})
	for _, s := range secondSpans {
		if s.Method() == "list.build" {
			t.Errorf("warm 304 unexpectedly ran list.build")
		}
	}

	// 2. Projection.Read with ListBoard emits board/list.lookup + board/list.lock (projection_cache & projection_slot).
	var proj todolist.Projection[string]
	boardSource := source.WithList(telemetry.ListBoard)

	runBoard := func() ([]causaltrace.Span, string) {
		reqCtx, endReq := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_board_proj")
		tc, _ := causaltrace.FromContext(reqCtx)
		_, err := proj.Read(reqCtx, boardSource, "q", func(ctx context.Context) (string, error) {
			bctx, endBuild := telemetry.ListPhase(ctx, telemetry.ListBoard, telemetry.PhaseBuild)
			_, endProj := telemetry.ListPhase(bctx, telemetry.ListBoard, telemetry.PhaseProject)
			endProj(4)
			endBuild(4)
			return "board-ok", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		endReq(nil, "")
		spans, _ := ring.Query(tc.TraceID(), 32)
		return spans, tc.SpanID()
	}

	missSpans, missRootID := runBoard()
	assertCausalMethods(t, missSpans, missRootID, telemetry.ListBoard, map[string]int{
		"list.lookup":  1,
		"list.build":   1,
		"list.project": 1,
		"list.lock":    2, // projection_cache + projection_slot
	})

	hitSpans, hitRootID := runBoard()
	assertCausalMethods(t, hitSpans, hitRootID, telemetry.ListBoard, map[string]int{
		"list.lookup": 1,
		"list.lock":   1, // projection_cache
	})
	for _, s := range hitSpans {
		if s.Method() == "list.build" {
			t.Errorf("projection cache hit unexpectedly ran list.build")
		}
	}
}

func assertCausalMethods(t *testing.T, spans []causaltrace.Span, rootSpanID, wantComponent string, want map[string]int) {
	t.Helper()
	byID := make(map[string]causaltrace.Span, len(spans))
	counts := map[string]int{}
	for _, s := range spans {
		byID[s.SpanID()] = s
		if s.SpanID() == rootSpanID {
			continue
		}
		counts[s.Method()]++
		if s.Component() != wantComponent {
			t.Errorf("span %s component = %q, want %q", s.Method(), s.Component(), wantComponent)
		}
		if _, ok := byID[s.ParentSpanID()]; !ok {
			// Parents may sort after/before depending on timestamp tie; check in second pass below.
		}
	}
	for _, s := range spans {
		if s.SpanID() == rootSpanID {
			continue
		}
		if _, ok := byID[s.ParentSpanID()]; !ok {
			t.Errorf("span %s parent %q missing from trace", s.Method(), s.ParentSpanID())
		}
	}
	for method, wantN := range want {
		if counts[method] != wantN {
			t.Errorf("method %s count = %d, want %d (all=%v)", method, counts[method], wantN, counts)
		}
	}
}
