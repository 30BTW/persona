package telemetry

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/nwverse/persona/server/internal/causaltrace"
)

func BenchmarkListTracingHotPath(b *testing.B) {
	run := func(ctx context.Context) {
		lookupCtx, endLookup := ListLookupCtx(ctx, ListTasks)
		ListLock(lookupCtx, ListTasks, "projection_cache")()
		endLookup(LookupHit)
	}

	b.Run("Untraced", func(b *testing.B) {
		ctx := context.Background()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			run(ctx)
		}
	})

	b.Run("CausalTrace", func(b *testing.B) {
		ring := causaltrace.NewRing(causaltrace.DefaultRingSize)
		ctx, end := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_bench_tel")
		defer end(nil, "")
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			run(ctx)
		}
	})

	b.Run("OTelAndCausalTrace", func(b *testing.B) {
		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
		prev := current.Swap(&Run{tracer: tp.Tracer(scopeName)})
		defer func() {
			current.Store(prev)
			_ = tp.Shutdown(context.Background())
		}()
		ring := causaltrace.NewRing(causaltrace.DefaultRingSize)
		cctx, endCausal := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_bench_otel")
		defer endCausal(nil, "")
		rctx, endRelayed := Relayed(cctx, "00-"+pageTrace+"-"+pageSpan+"-01")
		defer endRelayed(200)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			run(rctx)
		}
	})
}
