package placement

import (
	"context"
	"testing"
	"time"
)

func BenchmarkEvaluateCandidatesParallelVsSerial(b *testing.B) {
	items := make([]int, 8)
	for i := range items {
		items[i] = i
	}
	simulateRPC := func(_ context.Context, _ int, v int) bool {
		time.Sleep(2 * time.Millisecond) // sleep-ok: simulates 2ms per-node RPC latency in parallel vs serial throughput benchmark
		return v%2 == 0
	}

	b.Run("serial-limit-1", func(b *testing.B) {
		for b.Loop() {
			_ = EvaluateCandidates(context.Background(), 1, items, simulateRPC)
		}
	})
	b.Run("parallel-default-limit-4", func(b *testing.B) {
		for b.Loop() {
			_ = EvaluateCandidates(context.Background(), DefaultProbeConcurrency, items, simulateRPC)
		}
	})
}
