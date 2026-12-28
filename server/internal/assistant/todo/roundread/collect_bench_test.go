package roundread

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

type benchTurnLine struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Summary string `json:"summary"`
}

func makeBenchAgentPayloads(agents, lines int) [][][]byte {
	out := make([][][]byte, agents)
	for a := range agents {
		batch := make([][]byte, lines)
		for l := range lines {
			raw, _ := json.Marshal(benchTurnLine{
				Type:    "assistant",
				ID:      fmt.Sprintf("a%d-l%d", a, l),
				Text:    "deliverable payload text representing one agent transcript line parsed during summary extraction",
				Summary: "round summary line",
			})
			batch[l] = raw
		}
		out[a] = batch
	}
	return out
}

func decodeAgentLines(_ context.Context, lines [][]byte) (int, bool) {
	total := 0
	for _, raw := range lines {
		var line benchTurnLine
		if err := json.Unmarshal(raw, &line); err == nil {
			total += len(line.Text)
		}
	}
	return total, total > 0
}

func BenchmarkCollect_Serial(b *testing.B) {
	payloads := makeBenchAgentPayloads(8, 120)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		got := Collect(ctx, payloads, 1, decodeAgentLines)
		if len(got) != len(payloads) {
			b.Fatalf("len = %d, want %d", len(got), len(payloads))
		}
	}
}

func BenchmarkCollect_Bounded4(b *testing.B) {
	payloads := makeBenchAgentPayloads(8, 120)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		got := Collect(ctx, payloads, 4, decodeAgentLines)
		if len(got) != len(payloads) {
			b.Fatalf("len = %d, want %d", len(got), len(payloads))
		}
	}
}
