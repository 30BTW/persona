package routes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/telemetry"
)

type stubValidatorStore struct {
	ver string
}

func (s *stubValidatorStore) TodoListSourceVersion(context.Context) (string, error) {
	return s.ver, nil
}

func TestTaskValidatorRevisionIgnoresMovesAndGuardsUnsettledState(t *testing.T) {
	var cache PageValidatorCache
	page, err := assistantwire.ReadTaskPage(url.Values{"filter": {"active"}})
	if err != nil {
		t.Fatal(err)
	}
	store := &stubValidatorStore{ver: "100"}
	var rows, cats, gen, moves uint64 = 10, 2, 5, 1
	settledTaskRev := `W/"tr-settled-1"`
	unsettledTaskRev := `W/"tr-unsettled-1"`
	stale := false

	sourceFn := func() todolist.Source {
		return todolist.NewSource(store, false, time.Now, func() todolist.Version {
			return todolist.NewVersion(rows, cats, gen, "")
		}).WithTaskChanges(rows, moves)
	}
	revFn := func() (string, string, string) {
		return TaskValidatorRevision(context.Background(), sourceFn(), func() string {
			if stale {
				return unsettledTaskRev
			}
			return settledTaskRev
		})
	}

	var builds int
	serve := func(inm string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?filter=active", nil)
		if inm != "" {
			r.Header.Set("If-None-Match", inm)
		}
		w := httptest.NewRecorder()
		qKey, beforeVer, early := cache.TryEarlyNotModified(w, r, page, true, i18n.En, true, revFn)
		if early {
			return w
		}
		builds++
		snap := BuildSnapshot([]string{"task-1"}, settledTaskRev, true, true, false,
			func(string) bool { return true },
			func(s string) (assistantwire.TaskSummary, string, string) {
				return assistantwire.TaskSummary{ID: "todo_1", Title: assistantwire.TaskTitle(s), Phase: assistantwire.CoreTaskPhaseWorking}, s, ""
			},
			func(c *assistantwire.TaskListCounts, _ assistantwire.CoreTaskPhase) { c.Open++ },
			func(string) (any, any) { return nil, nil },
		)
		cache.ServeListPageAndRecord(w, r, page, snap, "", nil, true, qKey, beforeVer, revFn)
		return w
	}

	// Cold build populates the validator cache.
	cold := serve("")
	tag := cold.Header().Get("ETag")
	if cold.Code != http.StatusOK || tag == "" || builds != 1 {
		t.Fatalf("cold = (%d, tag=%q, builds=%d)", cold.Code, tag, builds)
	}

	// Advancing moves alone (e.g. settled no-op recheck) must NOT bust early 304.
	moves = 99
	hit := serve(tag)
	if hit.Code != http.StatusNotModified || builds != 1 {
		t.Fatalf("after moves bump: status=%d builds=%d, want 304 with 1 build", hit.Code, builds)
	}

	// While unsettled (stale=true during settle window), early 304 MUST miss so stale data is never served.
	stale = true
	unsettled := serve(tag)
	if builds != 2 {
		t.Fatalf("unsettled window: status=%d builds=%d, want miss (builds=2)", unsettled.Code, builds)
	}

	// Once settled with unchanged fingerprints, early 304 resumes hitting without another rebuild.
	stale = false
	resumed := serve(tag)
	if resumed.Code != http.StatusNotModified || builds != 2 {
		t.Fatalf("after settle: status=%d builds=%d, want 304 with 2 builds", resumed.Code, builds)
	}

	// Real invalidations (rows, categories, gen, storeVer, taskRev) must immediately miss early 304.
	mutations := []struct {
		name  string
		apply func()
	}{
		{"rows", func() { rows++ }},
		{"categories", func() { cats++ }},
		{"gen", func() { gen++ }},
		{"store_version", func() { store.ver = "101" }},
		{"task_revision", func() { settledTaskRev = `W/"tr-settled-2"` }},
	}
	for _, m := range mutations {
		beforeBuilds := builds
		m.apply()
		_ = serve(tag)
		if builds != beforeBuilds+1 {
			t.Errorf("%s mutation did not bypass early 304 (builds %d -> %d)", m.name, beforeBuilds, builds)
		}
	}
}

func BenchmarkTaskListConditional304(b *testing.B) {
	const taskCount = 300
	items := make([]assistantwire.TaskSummary, taskCount)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for i := range items {
		phase := assistantwire.CoreTaskPhaseWorking
		if i%5 == 0 {
			phase = assistantwire.CoreTaskPhaseNeedsYou
		} else if i%3 == 0 {
			phase = assistantwire.CoreTaskPhaseIdle
		}
		items[i] = assistantwire.TaskSummary{
			ID:                     assistantwire.TaskID(fmt.Sprintf("todo_%04d", i)),
			Manager:                assistantwire.AssistantID,
			Title:                  assistantwire.TaskTitle(fmt.Sprintf("Investigate steady-state latency and projection caching #%d", i)),
			Phase:                  phase,
			CreatedAt:              now.Add(-time.Duration(i) * time.Hour),
			UpdatedAt:              now.Add(-time.Duration(i) * time.Minute),
			EffectiveDirectionName: "Core Platform",
		}
	}
	page, err := assistantwire.ReadTaskPage(url.Values{"limit": {"200"}})
	if err != nil {
		b.Fatal(err)
	}
	taskRev := `W/"tr-task-v1-bench"`
	snap := BuildSnapshot(items, taskRev, true, true, false,
		func(assistantwire.TaskSummary) bool { return true },
		func(t assistantwire.TaskSummary) (assistantwire.TaskSummary, string, string) {
			return t, string(t.Title), "benchmark notes"
		},
		func(c *assistantwire.TaskListCounts, p assistantwire.CoreTaskPhase) {
			c.Open++
			if p == assistantwire.CoreTaskPhaseNeedsYou {
				c.NeedsYou++
			}
		},
		func(assistantwire.TaskSummary) (any, any) { return nil, nil },
	)

	store := &stubValidatorStore{ver: "42"}
	src := todolist.NewSource(store, false, time.Now, func() todolist.Version {
		return todolist.NewVersion(10, 1, 3, "")
	})
	revFn := func() (string, string, string) {
		return TaskValidatorRevision(context.Background(), src, func() string { return taskRev })
	}

	var warmCache PageValidatorCache
	warmReq := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=200", nil)
	warmW := httptest.NewRecorder()
	qKey, beforeVer, _ := warmCache.TryEarlyNotModified(warmW, warmReq, page, true, i18n.En, true, revFn)
	warmCache.ServeListPageAndRecord(warmW, warmReq, page, snap, "", nil, true, qKey, beforeVer, revFn)
	etag := warmW.Header().Get("ETag")

	b.Run("Before_BustedValidatorFullMarshal304", func(b *testing.B) {
		var cache PageValidatorCache
		var moves uint64
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			moves++
			req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=200", nil)
			req.Header.Set("If-None-Match", etag)
			w := httptest.NewRecorder()
			// Simulate the legacy validator key changing on every unrelated moves tick,
			// forcing a fallthrough to full page pagination + json.Marshal + ETag check.
			bustedRevFn := func() (string, string, string) {
				return fmt.Sprintf("%s|10|1|3|%d|42", taskRev, moves), taskRev, "42"
			}
			q, bv, early := cache.TryEarlyNotModified(w, req, page, true, i18n.En, true, bustedRevFn)
			if early {
				b.Fatal("expected busted validator miss")
			}
			cache.ServeListPageAndRecord(w, req, page, snap, "", nil, true, q, bv, bustedRevFn)
			if w.Code != http.StatusNotModified {
				b.Fatalf("status = %d, want 304", w.Code)
			}
		}
	})

	b.Run("After_Early304ShortCircuit", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=200", nil)
			req.Header.Set("If-None-Match", etag)
			w := httptest.NewRecorder()
			_, _, early := warmCache.TryEarlyNotModified(w, req, page, true, i18n.En, true, revFn)
			if !early || w.Code != http.StatusNotModified {
				b.Fatalf("early=%v status=%d, want true/304", early, w.Code)
			}
		}
	})

	b.Run("After_Early304ShortCircuit_CausalTrace", func(b *testing.B) {
		ring := causaltrace.NewRing(causaltrace.DefaultRingSize)
		tracedSrc := src.WithList(telemetry.ListTasks)
		reqCtx, endReq := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_bench_304")
		defer endReq(nil, "")
		tracedRevFn := func() (string, string, string) {
			return TaskValidatorRevisionCtx(reqCtx, tracedSrc, func(context.Context) string { return taskRev })
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=200", nil).WithContext(reqCtx)
			req.Header.Set("If-None-Match", etag)
			w := httptest.NewRecorder()
			_, _, early := warmCache.TryEarlyNotModified(w, req, page, true, i18n.En, true, tracedRevFn)
			if !early || w.Code != http.StatusNotModified {
				b.Fatalf("early=%v status=%d, want true/304", early, w.Code)
			}
		}
	})
}
