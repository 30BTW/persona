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

func BenchmarkProjectionReadCacheHit(b *testing.B) {
	version := projectionVersion("v1")
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version {
		return todolist.NewVersion(10, 2, 5, "")
	}).WithList(telemetry.ListTasks)

	var proj todolist.Projection[string]
	build := func(context.Context) (string, error) { return "cached-snapshot", nil }
	if _, err := proj.Read(context.Background(), source, "filter=active", build); err != nil {
		b.Fatal(err)
	}

	b.Run("Untraced", func(b *testing.B) {
		ctx := context.Background()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			got, err := proj.Read(ctx, source, "filter=active", build)
			if err != nil || got != "cached-snapshot" {
				b.Fatalf("Read = (%q, %v)", got, err)
			}
		}
	})

	b.Run("CausalTrace", func(b *testing.B) {
		ring := causaltrace.NewRing(causaltrace.DefaultRingSize)
		reqCtx, endReq := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_bench_proj")
		defer endReq(nil, "")
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			got, err := proj.Read(reqCtx, source, "filter=active", build)
			if err != nil || got != "cached-snapshot" {
				b.Fatalf("Read = (%q, %v)", got, err)
			}
		}
	})
}

func BenchmarkSourceServeWarm304(b *testing.B) {
	version := projectionVersion("v1")
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version {
		return todolist.NewVersion(10, 2, 5, "")
	}).WithList(telemetry.ListTodos)

	var replies todolist.FlightCache[string]
	build := func(w http.ResponseWriter, _ context.Context) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"todos":[{"id":"1"}]}`))
	}
	warmRec := httptest.NewRecorder()
	warmReq := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	source.Serve(warmRec, warmReq, "full", true, replies.Stats(), func(string, ...any) {},
		func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) {
			return replies.Begin(ctx, "all")
		}, build)
	etag := warmRec.Header().Get("ETag")
	if warmRec.Code != http.StatusOK || etag == "" {
		b.Fatalf("warm serve = (%d, etag=%q)", warmRec.Code, etag)
	}

	b.Run("Untraced", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
			req.Header.Set("If-None-Match", etag)
			rec := httptest.NewRecorder()
			source.Serve(rec, req, "full", true, replies.Stats(), func(string, ...any) {},
				func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) {
					return replies.Begin(ctx, "all")
				}, build)
			if rec.Code != http.StatusNotModified {
				b.Fatalf("status = %d, want 304", rec.Code)
			}
		}
	})

	b.Run("CausalTrace", func(b *testing.B) {
		ring := causaltrace.NewRing(causaltrace.DefaultRingSize)
		reqCtx, endReq := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_bench_serve")
		defer endReq(nil, "")
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil).WithContext(reqCtx)
			req.Header.Set("If-None-Match", etag)
			rec := httptest.NewRecorder()
			source.Serve(rec, req, "full", true, replies.Stats(), func(string, ...any) {},
				func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) {
					return replies.Begin(ctx, "all")
				}, build)
			if rec.Code != http.StatusNotModified {
				b.Fatalf("status = %d, want 304", rec.Code)
			}
		}
	})
}
