package kb

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// Foreground searches share the same disks and CPU as the index. By default two scans run at once; further callers wait
// with their own context instead of adding more parallel stat/read workers. Active callers include queued ones, so
// the index yields as soon as a search arrives, before it holds any index lock.
const (
	foregroundSearchSlots = 2
	// ForegroundSearchBudget is the assistant's own ceiling for one interactive KB query, below the MCP read-only
	// caller's 60 s deadline. It leaves time to report a retryable failure.
	ForegroundSearchBudget = 30 * time.Second
	searchQueueBudget      = 10 * time.Second
	searchWaitLogAfter     = 2 * time.Second
	searchSlowLogAfter     = 5 * time.Second
)

var (
	ErrSearchIncomplete = errors.New("knowledge search incomplete, please retry")
	ErrSearchBusy       = errors.New("knowledge search queue full, please retry shortly")
)

// Read limits once per store. Invalid overrides preserve bounded defaults.
func searchLimit(key string, fallback, ceiling int) int {
	n, err := strconv.Atoi(os.Getenv(key))
	if err != nil || n < 1 || n > ceiling {
		return fallback
	}
	return n
}

type searchGate struct {
	slots, capacity int
	wait            time.Duration
	outstanding     atomic.Int64 // includes parked hybrid readers and background searches
	mu              sync.Mutex
	running         int
	waiting         int // foreground waiters only
	changed         chan struct{}
	active          atomic.Int64
	last            atomic.Int64 // UnixNano of the latest search arrival
}

func (e *Engine) searchGateState() *searchGate {
	if g := e.Store.searchGate.Load(); g != nil {
		return g
	}
	g := &searchGate{changed: make(chan struct{}),
		slots:    searchLimit("PERSONA_KB_SEARCH_SLOTS", foregroundSearchSlots, 32),
		capacity: searchLimit("PERSONA_KB_SEARCH_QUEUE", 32, 1024),
		wait:     time.Duration(searchLimit("PERSONA_KB_SEARCH_WAIT_MS", int(searchQueueBudget/time.Millisecond), 60000)) * time.Millisecond,
	}
	if e.Store.searchGate.CompareAndSwap(nil, g) {
		return g
	}
	return e.Store.searchGate.Load()
}

// Signal under mu so a new background arrival cannot race past a waiting
// foreground reader. Cancellation of the last waiter can also enable work.
func (g *searchGate) signalLocked() {
	close(g.changed)
	g.changed = make(chan struct{})
}

func (g *searchGate) release() {
	g.mu.Lock()
	g.running--
	g.signalLocked()
	g.mu.Unlock()
}

func (g *searchGate) acquire(ctx context.Context, purged <-chan struct{}) bool {
	bg := isBackgroundSearch(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !bg {
		g.waiting++
		defer func() {
			g.waiting--
			if g.waiting == 0 && g.running < g.slots {
				g.signalLocked()
			}
		}()
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-purged:
			return false
		default:
		}
		if g.running < g.slots && (!bg || g.waiting == 0) {
			g.running++
			return true
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		case <-purged:
		}
		g.mu.Lock()
	}
}

type searchBudgetKey struct{}

// WithSearchBudget applies the caller's scan ceiling after admission.
// The parent deadline still bounds the entire request, including queueing.
func WithSearchBudget(parent context.Context, budget time.Duration) context.Context {
	return context.WithValue(parent, searchBudgetKey{}, min(budget, ForegroundSearchBudget))
}

type backgroundSearchKey struct{}
type searchSlotKey struct{}

type searchSlotLease struct {
	gate *searchGate
	held atomic.Bool
}

func searchSlotFromContext(ctx context.Context) *searchSlotLease {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(searchSlotKey{}).(*searchSlotLease)
	return v
}

// parkSearchSlot releases the caller's foreground scan slot while waiting on an
// in-flight hybrid view build, then reacquires a slot before resuming work.
// Keeping g.active incremented ensures background lanes continue to yield.
func parkSearchSlot(ctx context.Context, purged, first, second <-chan struct{}) bool {
	lease := searchSlotFromContext(ctx)
	if lease != nil && lease.held.CompareAndSwap(true, false) {
		lease.gate.release()
	}
	select {
	case <-purged:
		return false
	case <-ctx.Done():
		return false
	case <-first:
	case <-second:
	}
	if lease == nil {
		return true
	}
	start := time.Now()
	defer searchStatsFromContext(ctx).waitSlotDone(start)
	if !lease.gate.acquire(ctx, purged) {
		return false
	}
	lease.held.Store(true)
	return true
}

// WithBackgroundSearch marks ctx as a non-interactive search (such as an extension RPC read). It still shares the
// concurrent scan-slot cap so background searches cannot stampede disk I/O, but it does not stamp foreground search
// activity (SearchActive / LastSearchAt) or suppress background KB lanes.
func WithBackgroundSearch(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, backgroundSearchKey{}, true)
}

func isBackgroundSearch(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(backgroundSearchKey{}).(bool)
	return v
}

// beginSearch reserves one scan slot. Foreground callers also stamp SearchActive and LastSearchAt so background
// lanes yield; callers carrying WithBackgroundSearch skip foreground activity marking. The returned release is
// idempotent. A caller whose context ends while queued stops before reading any file.
func (e *Engine) beginSearch(ctx context.Context) (func(), error) {
	_, release, err := e.beginSearchContext(ctx)
	return release, err
}

func (e *Engine) beginSearchContext(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g := e.searchGateState()
	bg := isBackgroundSearch(ctx)
	stats := searchStatsFromContext(ctx)
	start := time.Now()
	if err := ctx.Err(); err != nil {
		return ctx, func() {}, err
	}
	if g.outstanding.Add(1) > int64(g.slots+g.capacity) {
		g.outstanding.Add(-1)
		stats.waitSlotDone(start)
		return ctx, func() {}, ErrSearchBusy
	}
	if !bg {
		g.last.Store(start.UnixNano())
		g.active.Add(1)
	}
	lease := &searchSlotLease{gate: g}
	release := func() {
		defer g.outstanding.Add(-1)
		if lease.held.CompareAndSwap(true, false) {
			g.release()
		}
		if !bg {
			g.active.Add(-1)
		}
	}
	budget, ok := ctx.Value(searchBudgetKey{}).(time.Duration)
	if !ok {
		budget = ForegroundSearchBudget
	}
	queue, stop := context.WithTimeout(ctx, min(g.wait, budget))
	admitted := g.acquire(queue, nil)
	stats.waitSlotDone(start)
	// A parent deadline or cancellation takes precedence over the local
	// queue timer. Return the parent on failure so callers can distinguish them.
	err := ctx.Err()
	if err == nil {
		err = queue.Err()
	}
	stop()
	lease.held.Store(admitted)
	if err != nil {
		release()
		return ctx, func() {}, err
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	if waited := time.Since(start); waited >= searchWaitLogAfter {
		e.logf("search: waited %s for a foreground scan slot (active %d)", waited.Round(time.Millisecond), g.active.Load())
	}
	var once atomic.Bool
	return context.WithValue(ctx, searchSlotKey{}, lease), func() {
		if once.CompareAndSwap(false, true) {
			cancel()
			release()
		}
	}, nil
}

// SearchActive reports whether a foreground search is running or waiting for a slot.
func (e *Engine) SearchActive() bool {
	g := e.Store.searchGate.Load()
	return g != nil && g.active.Load() > 0
}

// LastSearchAt is when the latest foreground search arrived; zero before the first one. The assistant's background
// gate treats a recent search as foreground activity even after the scan itself finished.
func (e *Engine) LastSearchAt() time.Time {
	g := e.Store.searchGate.Load()
	if g == nil {
		return time.Time{}
	}
	n := g.last.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// SetBackgroundWait installs the assistant's cooperative pressure gate for index updates. It is set once when a
// writable engine is opened, before the lane loop uses it; nil restores standalone behavior.
func (e *Engine) SetBackgroundWait(wait func(context.Context) error) { e.backgroundWait = wait }

// yieldBackground is called by an index update only where it holds no search-index lock.
func (e *Engine) yieldBackground(ctx context.Context) error {
	if e.backgroundWait == nil {
		return nil
	}
	return e.backgroundWait(ctx)
}

func (e *Engine) logSlowSearch(stats *searchRunStats, hits, matched int, reason, cause string) {
	if stats == nil {
		return
	}
	threshold := e.searchSlowAfter
	if threshold == 0 {
		threshold = searchSlowLogAfter
	}
	if time.Since(stats.started) < threshold && !kbwire.SearchStopIsIncomplete(reason) {
		return
	}
	// Counts, durations and closed enums only: never the query, a path or a document's text.
	e.find.mu.Lock()
	if held := e.find.textCharge.held; held != nil {
		stats.textGrant.Store(held.Load())
	}
	e.find.mu.Unlock()
	e.logf("%s", stats.slowLine(hits, matched, reason, cause))
}

// logSearchPhase names a slow phase without the query, a file path or an identity. It lets an operator tell a
// blocked directory walk, recording snapshot or index-state read from ordinary file scanning.
func (e *Engine) logSearchPhase(phase string, took time.Duration) {
	if took < searchWaitLogAfter {
		return
	}
	e.logf("search: %s took %s", phase, took.Round(time.Millisecond))
}
