package kbtools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
)

type timedFactReader struct {
	factRead
	delay time.Duration
}

func (r timedFactReader) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	select {
	case <-ctx.Done():
		return nil
	case <-time.After(r.delay):
		return r.factRead
	}
}

func BenchmarkMainFactsLatency(b *testing.B) {
	const query = "orchard irrigation schedule"
	row := wire.MemoryEntry{ID: "orchard", Text: "Orchard irrigation schedule starts Thursday.", Layer: "fact", SourceRef: "external:notes.md", Status: "active"}
	entry, ok, _ := memoryapp.FromWire(row)
	if !ok {
		b.Fatal("invalid fixture")
	}
	archive := func(ctx context.Context, _ *kb.Engine, _ string) []memoryapp.Entry {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(505 * time.Millisecond):
			return []memoryapp.Entry{entry}
		}
	}
	page := func(rows ...wire.MemoryEntry) factRead {
		return factRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: rows}}}}
	}
	failure := factRead{{Err: context.DeadlineExceeded}}
	for name, reader := range map[string]timedFactReader{
		"result":   {page(row), 700 * time.Millisecond},
		"empty":    {page(), 700 * time.Millisecond},
		"failure":  {failure, 700 * time.Millisecond},
		"deadline": {failure, 3 * time.Second},
	} {
		b.Run(name, func(b *testing.B) {
			c := NewWithSync(newHost(b), reader)
			ctx := WithMemoryPersonal(b.Context(), true)
			var worst time.Duration
			var hits int
			for b.Loop() {
				start := time.Now()
				rows := c.mainFacts(ctx, query, archive)
				worst = max(worst, time.Since(start))
				if len(rows) > 0 {
					hits++
				}
			}
			b.ReportMetric(float64(worst.Microseconds())/1000, "ms/max")
			b.ReportMetric(float64(hits)/float64(b.N), "hits/op")
		})
	}
}
