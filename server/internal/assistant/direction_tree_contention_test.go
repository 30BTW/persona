//go:build !assistant_shard || assistant_todo

package assistant

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// TestDirectionTreeRefreshUnderSearchContention measures the real direction-tree refresh build latency against
// PostgreSQL while concurrent search rebuild/swap/backfill transactions contend for the same pool and rebuild row
// (#32358). It records the latency distribution and asserts the tree still reflects the persisted tasks
// consistently; direction_tree.go itself is not modified.
func TestDirectionTreeRefreshUnderSearchContention(t *testing.T) {
	dsn := newMigratedDatabase(t, db.ManagerSet)
	ctx := t.Context()
	store, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)

	hub := newFakeHub()
	s := newServiceOn(t, hub, store)

	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("dt-contend-%d", i)
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: id, Title: fmt.Sprintf("contention task %d", i), CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}

	// Concurrent search refresh contention on the same database/pool.
	const convs = 4
	keys := make([]db.SearchConversationKey, 0, convs)
	for c := 0; c < convs; c++ {
		keys = append(keys, db.SearchConversationKey{MachineID: "srv", SessionID: fmt.Sprintf("dt-c%d", c)})
	}
	var contendWg sync.WaitGroup
	stop := make(chan struct{})
	for w := 0; w < 4; w++ {
		contendWg.Add(1)
		go func(id int) {
			defer contendWg.Done()
			for i := 0; i < 30; i++ {
				select {
				case <-stop:
					return
				default:
				}
				gen := fmt.Sprintf("dtgen-%d-%d", id, i)
				_ = store.BeginSearchRebuild(ctx, gen, int64(id*100+i))
				for _, k := range keys {
					_ = store.PutSearchStagePage(ctx, gen, k.MachineID, k.SessionID, "h", 1, "p",
						[]db.SearchItemRow{{Seq: 1, ItemID: "x#0", Role: "user", Body: "word", Folded: "word",
							Checksum: db.SearchRowChecksum(1, "x#0", "user", "word", "word"), PrefixHash: "p"}})
				}
				_ = store.SwapSearchStage(ctx, gen, int64(id*100+i), keys)
			}
		}(w)
	}

	// Time real full direction-tree builds while contention is active.
	var latencies []time.Duration
	for i := 0; i < 24; i++ {
		start := time.Now()
		res := s.buildDirectionTreeResult(ctx, time.Now(), uint64(i+1))
		latencies = append(latencies, time.Since(start))
		if res == nil {
			t.Fatal("direction tree build returned nil under contention")
		}
	}
	close(stop)
	contendWg.Wait()

	xs := append([]time.Duration(nil), latencies...)
	sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
	var sum time.Duration
	for _, x := range xs {
		sum += x
	}
	t.Logf("METRIC direction_tree refresh under search contention: n=%d avg=%s p50=%s p95=%s max=%s",
		len(xs), sum/time.Duration(len(xs)), xs[len(xs)/2], xs[int(float64(len(xs)-1)*0.95)], xs[len(xs)-1])

	// After contention settles, a fresh build is consistent and still contains every seeded task.
	res := s.buildDirectionTreeResult(ctx, time.Now(), 999)
	if res == nil {
		t.Fatal("final direction tree build nil")
	}
	for i := 0; i < 5; i++ {
		if !strings.Contains(string(res.body), fmt.Sprintf("contention task %d", i)) {
			t.Fatalf("final direction tree missing contention task %d", i)
		}
	}
}
