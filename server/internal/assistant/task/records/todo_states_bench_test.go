package records

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

type versionedStateTable struct {
	stateTable
	seq       string
	seqCalls  int
	diffCalls int
}

func (v *versionedStateTable) TodoListSourceVersion(context.Context) (string, error) {
	v.seqCalls++
	return v.seq, nil
}

func (v *versionedStateTable) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	v.diffCalls++
	return v.stateTable.ListTodoStateChanges(ctx, ids, known)
}

func BenchmarkStatesSteady2260(b *testing.B) {
	const count = 2260
	ids := make([]string, count)
	versions := make(map[string]string, count)
	for i := range count {
		id := fmt.Sprintf("todo_%04d", i)
		ids[i] = id
		versions[id] = "1735500000,1735500001;100(0,1);101(0,1);102(0,1)"
	}
	table := &versionedStateTable{
		stateTable: stateTable{versions: versions},
		seq:        "42",
	}
	h, mu := &TodoHistory[int]{states: historyCache[todoState]{limit: briefHistoryBytes}}, &sync.RWMutex{}
	ctx := context.Background()
	if got, err := States(ctx, mu, &h, table, ids); err != nil || len(got) != count {
		b.Fatalf("warmup: len=%d err=%v", len(got), err)
	}
	table.seqCalls, table.diffCalls = 0, 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := States(ctx, mu, &h, table, ids)
		if err != nil || len(got) != count {
			b.Fatalf("States: len=%d err=%v", len(got), err)
		}
	}
	b.ReportMetric(float64(table.diffCalls)/float64(b.N), "db-diff-calls/op")
	b.ReportMetric(float64(table.seqCalls)/float64(b.N), "db-seq-calls/op")
}
