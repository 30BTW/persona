package inboxview

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Benchmarks for the inbox list read hot paths touched when projections and
// hint maps are cloned per read. The Current hit path copies the cached hints
// map to isolate the reader from later edits, and Project builds the requested
// id scope before filtering hints and link rows.
var inboxViewBenchSink any

type lookupCase struct {
	name     string
	rows     int
	hints    int
	emptyMap bool
}

func BenchmarkCurrentLookupHit(b *testing.B) {
	shape := Shape{all: true, owner: true, lang: i18n.En}
	cutoff := time.Unix(1700000000, 0)

	cases := []lookupCase{
		{name: "hints_nil", rows: 20},
		{name: "hints_empty", rows: 20, emptyMap: true},
		{name: "hints_20", rows: 20, hints: 20},
		{name: "hints_200", rows: 200, hints: 200},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			c, hit := newCachedCurrent(tc, shape, cutoff)

			var out Hints
			if _, _, ok := c.Lookup(hit, shape, tc.rows, cutoff, &out); !ok {
				b.Fatal("expected a clean cache hit")
			}
			if tc.hints > 0 && len(out) != tc.hints {
				b.Fatalf("cached hints length = %d, want %d", len(out), tc.hints)
			}
			inboxViewBenchSink = out

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out = nil
				raws, ids, ok := c.Lookup(hit, shape, tc.rows, cutoff, &out)
				if !ok || len(raws) != tc.rows || len(ids) != tc.rows {
					b.Fatal("cache hit returned an unexpected listing")
				}
			}
			inboxViewBenchSink = out
		})
	}
}

func newCachedCurrent(tc lookupCase, shape Shape, cutoff time.Time) (*Current, *Read) {
	c := &Current{}
	r := StartRead(false)

	var hints Hints
	switch {
	case tc.emptyMap:
		hints = Hints{}
	case tc.hints > 0:
		hints = make(Hints, tc.hints)
		for i := range tc.hints {
			id := fmt.Sprintf("item-%04d", i)
			hints[id] = NewItem(nil, fmt.Sprintf("task-forward-%04d", i), fmt.Sprintf("task-agent-%04d", i))
		}
	}

	ids := make([]string, tc.rows)
	raws := make([][]byte, tc.rows)
	for i := range tc.rows {
		ids[i] = fmt.Sprintf("item-%04d", i)
		raws[i] = []byte(`{"id":"` + ids[i] + `"}`)
	}

	if _, _, ok := c.Lookup(r, shape, tc.rows, cutoff, &hints); ok {
		panic("expected the first Lookup to miss and build the listing")
	}
	c.Publish(r, ids, raws, &hints)
	return c, StartRead(false)
}

type projectCase struct {
	name  string
	items int
	extra int
}

func BenchmarkProjectScoped(b *testing.B) {
	cases := []projectCase{
		// All ids in scope: isolates the per-read id-scope map itself.
		{name: "typical_20", items: 20, extra: 0},
		{name: "large_200", items: 200, extra: 0},
		// A smaller share of hints and rows outside the requested id set.
		{name: "filtered_200", items: 200, extra: 20},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			ids, hints, rows, summaries := buildScopedProjection(tc.items, tc.extra)
			batch := NewTaskBatch(summaries, nil)

			links := func(context.Context, []string) ([]db.InboxTodoLink, error) {
				return rows, nil
			}
			summariesFn := func(context.Context, map[string]bool, map[string]bool) (TaskBatch, error) {
				return batch, nil
			}

			ctx := context.Background()
			got, err := Project(ctx, i18n.En, ids, hints, links, nil, summariesFn)
			if err != nil {
				b.Fatal(err)
			}
			if len(got) == 0 {
				b.Fatal("expected non-empty projections")
			}
			inboxViewBenchSink = got

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				got, err = Project(ctx, i18n.En, ids, hints, links, nil, summariesFn)
				if err != nil {
					b.Fatal(err)
				}
			}
			inboxViewBenchSink = got
		})
	}
}

// buildScopedProjection creates in-scope items plus out-of-scope hints and
// link rows that the id-scope filter must discard, mirroring a page of the
// inbox read with a few references outside the requested id set.
func buildScopedProjection(items, extra int) (
	ids []string,
	hints Hints,
	rows []db.InboxTodoLink,
	summaries map[string]assistantwire.TaskSummary,
) {
	ids = make([]string, items)
	hints = make(Hints, items+extra)
	rows = make([]db.InboxTodoLink, 0, 2*(items+extra))
	summaries = make(map[string]assistantwire.TaskSummary, 3*items)

	addItem := func(id, forward, backlink string) {
		hints[id] = NewItem(nil, forward, fmt.Sprintf("agent-%s", id))
		rows = append(rows,
			db.InboxTodoLink{
				InboxItem: id, Todo: forward, LinkID: "link-url-" + id,
				State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceURL,
			},
			db.InboxTodoLink{
				InboxItem: id, Todo: backlink, Backlink: true,
				State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan,
			},
		)
		summaries[forward] = assistantwire.TaskSummary{ID: assistantwire.TaskID(forward), Title: "Forward task", Phase: assistantwire.CoreTaskPhaseWorking}
		summaries[backlink] = assistantwire.TaskSummary{ID: assistantwire.TaskID(backlink), Title: "Backlink task", Phase: assistantwire.CoreTaskPhaseIdle}
		summaries["agent-"+id] = assistantwire.TaskSummary{ID: assistantwire.TaskID("agent-" + id), Title: "Agent task", Phase: assistantwire.CoreTaskPhaseIdle}
	}

	for i := range items {
		id := fmt.Sprintf("item-%04d", i)
		ids[i] = id
		addItem(id, fmt.Sprintf("task-forward-%04d", i), fmt.Sprintf("task-back-%04d", i))
	}
	for j := range extra {
		id := fmt.Sprintf("outside-%04d", j)
		addItem(id, fmt.Sprintf("outside-forward-%04d", j), fmt.Sprintf("outside-back-%04d", j))
	}
	return ids, hints, rows, summaries
}
