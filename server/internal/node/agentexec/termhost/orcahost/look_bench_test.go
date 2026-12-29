package orcahost

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

type benchProcessLocal struct {
	testLocal
	scans atomic.Int64
}

func (l *benchProcessLocal) Processes(time.Duration) (map[string][]Process, error) {
	l.scans.Add(1)
	return l.table, nil
}

func newBenchReadHost(b *testing.B) (*orcarttest.Fake, *Host, *benchProcessLocal) {
	b.Helper()
	fake := orcarttest.New(b)
	now := time.Now()
	wtID := "repo::" + orcaCwd
	row1 := orcarttest.Agent("tab1:leaf1", "claude", "working")
	row1["updatedAt"] = now.UnixMilli()
	row2 := orcarttest.Agent("tab2:leaf2", "codex", "done")
	row2["updatedAt"] = now.UnixMilli()
	fake.SetTerminals(
		orcarttest.Terminal("term_1", "tab1", "leaf1", wtID, orcaCwd, "refs/heads/main", "claude-1", "claude"),
		orcarttest.Terminal("term_2", "tab2", "leaf2", wtID, orcaCwd, "refs/heads/main", "codex-2", "codex"),
	)
	fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main", row1, row2))
	local := &benchProcessLocal{
		testLocal: testLocal{
			table: map[string][]Process{
				"tab1:leaf1": {NewProcess(1001, "claude", orcaCwd, now.Add(-time.Minute), "b1")},
				"tab2:leaf2": {NewProcess(1002, "codex", orcaCwd, now.Add(-time.Minute), "b2")},
			},
		},
	}
	h := New(&orcart.Client{MetaPath: fake.MetaPath}, local)
	if _, err := h.Snapshot(b.Context()); err != nil {
		b.Fatalf("warmup Snapshot: %v", err)
	}
	fake.Reset()
	local.scans.Store(0)
	return fake, h, local
}

func runConcurrentReadBench(b *testing.B, concurrency int, call func(*Host) error) {
	fake, h, local := newBenchReadHost(b)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		h.mu.Lock()
		h.view = nil
		h.viewAt = time.Time{}
		h.mu.Unlock()
		var ready, done sync.WaitGroup
		ready.Add(concurrency)
		done.Add(concurrency)
		start := make(chan struct{})
		errCh := make(chan error, concurrency)
		for range concurrency {
			go func() {
				defer done.Done()
				ready.Done()
				select {
				case <-start:
				case <-ctx.Done():
					return
				}
				if err := call(h); err != nil {
					errCh <- err
				}
			}()
		}
		ready.Wait()
		b.StartTimer()
		close(start)
		done.Wait()
		b.StopTimer()
		close(errCh)
		for err := range errCh {
			b.Fatalf("concurrent read failed: %v", err)
		}
		b.StartTimer()
	}
	b.StopTimer()
	listCalls := float64(fake.Count("terminal.list"))
	worktreeCalls := float64(fake.Count("worktree.ps"))
	scanCalls := float64(local.scans.Load())
	ops := float64(b.N)
	b.ReportMetric((listCalls+worktreeCalls)/ops, "base_rpcs/op")
	b.ReportMetric(listCalls/ops, "list_rpcs/op")
	b.ReportMetric(worktreeCalls/ops, "worktree_rpcs/op")
	b.ReportMetric(scanCalls/ops, "scans/op")
}

func BenchmarkConcurrentSnapshot(b *testing.B) {
	b.Run("8_way", func(b *testing.B) {
		ctx := b.Context()
		runConcurrentReadBench(b, 8, func(h *Host) error {
			_, err := h.Snapshot(ctx)
			return err
		})
	})
}

func BenchmarkConcurrentAgents(b *testing.B) {
	b.Run("8_way", func(b *testing.B) {
		ctx := b.Context()
		runConcurrentReadBench(b, 8, func(h *Host) error {
			_, err := h.Agents(ctx)
			return err
		})
	})
}
