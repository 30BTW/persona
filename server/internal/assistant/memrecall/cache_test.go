package memrecall

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type fakeBatchSource struct {
	mu     sync.Mutex
	now    time.Time
	gen    uint64
	reads  int
	batch  []string
	failed bool
	onRead func(n int)
}

func (f *fakeBatchSource) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeBatchSource) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *fakeBatchSource) read(_ context.Context) ([]string, bool) {
	f.mu.Lock()
	f.reads++
	n, b, failed, hook := f.reads, slices.Clone(f.batch), f.failed, f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return b, failed
}

func (f *fakeBatchSource) generation() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen
}

func (f *fakeBatchSource) readCount(t *testing.T, c *BatchCache[[]string]) int {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Wait(waitCtx); err != nil {
		t.Fatalf("background read did not finish: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// TestBatchCacheStaleWhileRevalidateAndBackoff verifies stale-cache resilience end-to-end:
//   - same-generation failures retain a non-empty previous good batch up to 15m;
//   - bounded exponential backoff follows 10s -> 20s -> 30s (capped at 30s);
//   - sustained failures past 15m clear the stale batch;
//   - a subsequent full success resets failures to 0 and refreshes goodAt;
//   - a generation change refreshes cleanly without carrying over stale entries.
func TestBatchCacheStaleWhileRevalidateAndBackoff(t *testing.T) {
	ctx := context.Background()
	errSlow := errors.New("slow")
	src := &fakeBatchSource{
		now:   time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		batch: []string{"proj-alpha:rule-1"},
	}
	c := NewBatchCache(src.read, src.generation, func(b []string) bool { return len(b) > 0 }, src.clock)

	// 1. Initial healthy read caches batch for 1 minute.
	got, err := c.Get(ctx, time.Second, errSlow)
	if err != nil || !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 1 {
		t.Fatalf("initial read: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}
	src.advance(59 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 1 {
		t.Fatalf("within fresh window: reads=%d want 1", src.readCount(t, c))
	}

	// 2. Refresh fails (#1 -> 10s backoff): keeps previous good batch.
	src.mu.Lock()
	src.batch, src.failed = nil, true
	src.mu.Unlock()
	src.advance(2 * time.Second) // t = 61s
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 2 {
		t.Fatalf("fail #1: got=%v reads=%d", got, src.readCount(t, c))
	}
	if c.Failures() != 1 {
		t.Fatalf("failures after #1 = %d, want 1", c.Failures())
	}

	// 9s later (< 10s): must not retry yet, still serves retained batch.
	src.advance(9 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 2 {
		t.Fatalf("backoff #1 fired early: got=%v reads=%d", got, src.readCount(t, c))
	}

	// 11s after #1 (>= 10s): retry #2 fails -> 20s backoff, still retains good batch.
	src.advance(2 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 3 {
		t.Fatalf("fail #2: got=%v reads=%d", got, src.readCount(t, c))
	}
	if c.Failures() != 2 {
		t.Fatalf("failures after #2 = %d, want 2", c.Failures())
	}

	// 19s later (< 20s): must not retry yet.
	src.advance(19 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 3 {
		t.Fatalf("backoff #2 fired early: reads=%d", src.readCount(t, c))
	}

	// 21s after #2 (>= 20s): retry #3 fails -> 30s backoff cap, still retains good batch.
	src.advance(2 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 4 {
		t.Fatalf("fail #3: got=%v reads=%d", got, src.readCount(t, c))
	}
	if c.Failures() != 3 {
		t.Fatalf("failures after #3 = %d, want 3", c.Failures())
	}

	// 29s later (< 30s): must not retry yet.
	src.advance(29 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 4 {
		t.Fatalf("backoff #3 fired early: reads=%d", src.readCount(t, c))
	}

	// 31s after #3 (>= 30s): retry #4 fails -> stays capped at 30s, still within 15m of goodAt.
	src.advance(2 * time.Second)
	if got, _ = c.Get(ctx, time.Second, errSlow); !slices.Equal(got, []string{"proj-alpha:rule-1"}) || src.readCount(t, c) != 5 {
		t.Fatalf("fail #4: got=%v reads=%d", got, src.readCount(t, c))
	}

	// 3. Advance past 15m from goodAt while still inside the 30s retry window:
	// stale batch must be cleared immediately rather than served indefinitely.
	src.advance(14 * time.Minute) // > 15m from t=0
	if got, _ = c.Get(ctx, time.Second, errSlow); len(got) != 0 || src.readCount(t, c) != 6 {
		t.Fatalf("past 15m stale ceiling: got=%v reads=%d, want empty", got, src.readCount(t, c))
	}

	// 4. Full-source recovery resets failure count to 0 and refreshes goodAt.
	src.mu.Lock()
	src.batch, src.failed = []string{"proj-alpha:rule-2"}, false
	src.mu.Unlock()
	src.advance(31 * time.Second)
	_, _ = c.Get(ctx, time.Second, errSlow)
	if src.readCount(t, c) != 7 {
		t.Fatalf("recovery read count = %d, want 7", src.readCount(t, c))
	}
	if got = c.Cached(ctx); !slices.Equal(got, []string{"proj-alpha:rule-2"}) || c.Failures() != 0 {
		t.Fatalf("after recovery: got=%v failures=%d", got, c.Failures())
	}

	// Subsequent failure after recovery restarts backoff at 10s and retains the newly refreshed batch.
	src.mu.Lock()
	src.batch, src.failed = nil, true
	src.mu.Unlock()
	src.advance(61 * time.Second)
	_, _ = c.Get(ctx, time.Second, errSlow)
	if src.readCount(t, c) != 8 || c.Failures() != 1 {
		t.Fatalf("post-recovery fail #1: reads=%d failures=%d", src.readCount(t, c), c.Failures())
	}
	if got = c.Cached(ctx); !slices.Equal(got, []string{"proj-alpha:rule-2"}) {
		t.Fatalf("post-recovery retained batch = %v, want rule-2", got)
	}

	// 5. Generation change must NOT keep stale data from the previous generation.
	src.mu.Lock()
	src.gen++
	src.mu.Unlock()
	if got, err = c.Get(ctx, time.Second, errSlow); err != nil || len(got) != 0 || src.readCount(t, c) != 9 {
		t.Fatalf("gen change with failure: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}
	if c.Failures() != 1 {
		t.Fatalf("new gen failures = %d, want 1", c.Failures())
	}
}

// TestBatchCacheConcurrentReadsAndGenBump exercises concurrent callers under -race.
func TestBatchCacheConcurrentReadsAndGenBump(t *testing.T) {
	ctx := context.Background()
	errSlow := errors.New("slow")
	src := &fakeBatchSource{
		now:   time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		batch: []string{"proj-alpha:v1"},
	}
	c := NewBatchCache(src.read, src.generation, func(b []string) bool { return len(b) > 0 }, src.clock)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := c.Get(ctx, 2*time.Second, errSlow)
			if err != nil || len(b) != 1 {
				t.Errorf("concurrent Get = %v %v", b, err)
			}
		}()
	}
	wg.Wait()
	if n := src.readCount(t, c); n != 1 {
		t.Fatalf("8 concurrent cold callers triggered %d reads, want 1", n)
	}

	// Generation changes mid-read -> cache follows up with a read for the new generation.
	src.mu.Lock()
	src.gen++
	src.batch = []string{"proj-alpha:v2"}
	src.onRead = func(n int) {
		if n == 2 {
			src.mu.Lock()
			src.gen++
			src.batch = []string{"proj-alpha:v3"}
			src.mu.Unlock()
		}
	}
	src.mu.Unlock()
	got, err := c.Get(ctx, 2*time.Second, errSlow)
	if err != nil || !slices.Equal(got, []string{"proj-alpha:v3"}) || src.readCount(t, c) != 3 {
		t.Fatalf("mid-read gen change: got=%v err=%v reads=%d", got, err, src.readCount(t, c))
	}
}
