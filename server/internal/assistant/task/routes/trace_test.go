package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/telemetry"
)

type staticSourceVersion string

func (v staticSourceVersion) TodoListSourceVersion(context.Context) (string, error) {
	return string(v), nil
}

func TestServeTaskListCausalTrace200AndEarly304(t *testing.T) {
	ring := causaltrace.NewRing(64)
	var validators PageValidatorCache
	var proj todolist.Projection[ListSnapshot]
	var viewBook revision.View
	var revBook revision.Book

	page, err := assistantwire.ReadTaskPage(url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	source := todolist.NewSource(staticSourceVersion("store-1"), false, time.Now, func() todolist.Version {
		return todolist.NewVersion(1, 1, 1, "")
	}).WithList(telemetry.ListTasks)

	var builds int
	serve := func(inm string) (*httptest.ResponseRecorder, []causaltrace.Span, string) {
		reqCtx, endReq := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_tasks_e2e")
		tc, _ := causaltrace.FromContext(reqCtx)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil).WithContext(reqCtx)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		listCtx := ListContext(req.Context(), page)

		validators.ServeTaskList(listCtx, rec, req, page, true, i18n.En, &proj, source,
			func(rctx context.Context) string {
				_, _, _ = viewBook.TaskFingerprintsCtx(rctx, &revBook, 0)
				return `W/"task-rev-1"`
			},
			func(bctx context.Context) (ListSnapshot, error) {
				builds++
				todolist.RunPhase(bctx, telemetry.ListTasks, telemetry.PhaseSettings, func(context.Context) struct{} {
					return struct{}{}
				})
				_, _ = todolist.RunPhaseRows(bctx, telemetry.ListTasks, telemetry.PhaseCollect, func(cctx context.Context) ([]string, error) {
					telemetry.ListLock(cctx, "", "todo_book")()
					return []string{"task-1"}, nil
				})
				_, endProj := telemetry.ListPhase(bctx, telemetry.ListTasks, telemetry.PhaseProject)
				endProj(1)
				return BuildSnapshot([]string{"Ship tracing"}, `W/"task-rev-1"`, true, true, false,
					func(string) bool { return true },
					func(title string) (assistantwire.TaskSummary, string, string) {
						return assistantwire.TaskSummary{
							ID:    "todo_1",
							Title: assistantwire.TaskTitle(title),
							Phase: assistantwire.CoreTaskPhaseWorking,
						}, title, ""
					},
					func(c *assistantwire.TaskListCounts, _ assistantwire.CoreTaskPhase) { c.Open++ },
					func(string) (any, any) { return nil, nil },
				), nil
			},
			func(err error) bool {
				if err != nil {
					t.Errorf("unexpected build error: %v", err)
					return true
				}
				return false
			},
		)
		endReq(nil, "")
		spans, _ := ring.Query(tc.TraceID(), 64)
		return rec, spans, tc.SpanID()
	}

	// 1. Cold 200 emits full phase tree + lock waits under bus/http.request.
	first, coldSpans, coldRoot := serve("")
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" || builds != 1 {
		t.Fatalf("cold 200 = (%d, etag=%q, builds=%d)", first.Code, etag, builds)
	}
	coldCounts := countTraceMethods(t, coldSpans, coldRoot, telemetry.ListTasks)
	for _, want := range []string{
		telemetry.PhaseRevision,
		"list.lookup",
		telemetry.PhaseBuild,
		telemetry.PhaseSettings,
		telemetry.PhaseCollect,
		telemetry.PhaseProject,
		telemetry.PhaseEncode,
		telemetry.PhaseLock,
	} {
		if coldCounts[want] == 0 {
			t.Errorf("cold 200 missing %s span (got %v)", want, coldCounts)
		}
	}

	// 2. Early 304 skips build/encode and still emits revision, view_book + validator_cache locks, and lookup hit.
	second, earlySpans, earlyRoot := serve(etag)
	if second.Code != http.StatusNotModified || second.Header().Get("ETag") != etag || builds != 1 {
		t.Fatalf("early 304 = (%d, etag=%q, builds=%d)", second.Code, second.Header().Get("ETag"), builds)
	}
	earlyCounts := countTraceMethods(t, earlySpans, earlyRoot, telemetry.ListTasks)
	if earlyCounts[telemetry.PhaseRevision] != 1 || earlyCounts["list.lookup"] != 1 || earlyCounts[telemetry.PhaseLock] < 2 {
		t.Fatalf("early 304 spans = %v, want revision=1, list.lookup=1, list.lock>=2", earlyCounts)
	}
	if earlyCounts[telemetry.PhaseBuild] != 0 || earlyCounts[telemetry.PhaseEncode] != 0 {
		t.Errorf("early 304 unexpectedly emitted build/encode: %v", earlyCounts)
	}

	// 3. BoardRevisionViews emits a single board/list.lock span under bus/http.request.
	bCtx, endBoard := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_board_views")
	btc, _ := causaltrace.FromContext(bCtx)
	revCtx, endRev := telemetry.ListPhase(bCtx, telemetry.ListBoard, telemetry.PhaseRevision)
	_, _, _, _ = viewBook.BoardRevisionViews(revCtx, &revBook)
	endRev(-1)
	endBoard(nil, "")
	boardSpans, _ := ring.Query(btc.TraceID(), 16)
	boardCounts := countTraceMethods(t, boardSpans, btc.SpanID(), telemetry.ListBoard)
	if boardCounts[telemetry.PhaseRevision] != 1 || boardCounts[telemetry.PhaseLock] != 1 {
		t.Fatalf("BoardRevisionViews spans = %v, want revision=1, list.lock=1", boardCounts)
	}
}

func countTraceMethods(t *testing.T, spans []causaltrace.Span, rootSpanID, wantComponent string) map[string]int {
	t.Helper()
	byID := make(map[string]causaltrace.Span, len(spans))
	counts := map[string]int{}
	for _, s := range spans {
		byID[s.SpanID()] = s
	}
	for _, s := range spans {
		if s.SpanID() == rootSpanID {
			continue
		}
		if s.Component() != wantComponent {
			t.Errorf("span %s component = %q, want %q", s.Method(), s.Component(), wantComponent)
		}
		if _, ok := byID[s.ParentSpanID()]; !ok {
			t.Errorf("span %s parent %q missing from trace", s.Method(), s.ParentSpanID())
		}
		counts[s.Method()]++
	}
	return counts
}
