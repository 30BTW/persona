package causaltrace

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
)

const (
	// EnvTraceRingSize optionally tunes the per-process ring buffer size (clamped to [MinRingSize, MaxRingSize]).
	EnvTraceRingSize = "PERSONA_TRACE_RING_SIZE"

	sampleCapacity  = 512
	DefaultRingSize = 4096
	MinRingSize     = 256
	MaxRingSize     = 32768

	DefaultQueryLimit  = 200
	DefaultRecentLimit = 50
	MaxQueryLimit      = 500
)

func ringSizeFromEnv() int {
	return clampRingSize(parseIntEnv(os.Getenv(EnvTraceRingSize), DefaultRingSize))
}

func clampRingSize(n int) int {
	if n <= 0 {
		return DefaultRingSize
	}
	if n < MinRingSize {
		return MinRingSize
	}
	if n > MaxRingSize {
		return MaxRingSize
	}
	return n
}

func parseIntEnv(raw string, def int) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// Ring is a bounded, concurrency-safe circular buffer of causal spans for one process.
type Ring struct {
	mu         sync.RWMutex
	slots      []Span
	head       uint64
	count      int
	evicted    uint64
	samples    []Span
	nextSample int
	log        *sampleLog
}

// NewRing creates a fixed-capacity ring buffer. Capacity <= 0 uses DefaultRingSize.
// Explicit small positive capacities are allowed for unit tests when below MinRingSize;
// environment configuration uses ringSizeFromEnv which clamps to [MinRingSize, MaxRingSize].
func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = DefaultRingSize
	}
	if capacity > MaxRingSize {
		capacity = MaxRingSize
	}
	return &Ring{slots: make([]Span, capacity)}
}

var (
	defaultOnce sync.Once
	defaultRing *Ring
)

// Default returns the process-global bounded trace ring buffer.
func Default() *Ring {
	defaultOnce.Do(func() {
		defaultRing = NewRing(ringSizeFromEnv())
	})
	return defaultRing
}

// IsHeartbeatSpan identifies periodic bus and HTTP probes.
func IsHeartbeatSpan(s Span) bool {
	return isHeartbeat(s.component, s.method)
}

func isHeartbeat(component, method string) bool {
	return component == "bus" && method == "assistant.health_deep" ||
		component == "http" && IsHeartbeatRoute(method)
}

// IsHeartbeatRoute matches only the fixed HTTP probe patterns on the public mux.
func IsHeartbeatRoute(method string) bool {
	return method == "GET /api/v1/health" || method == "GET /api/v1/health/deep" || method == "GET /api/v1/ready"
}

func exceptional(s Span) bool { return s.stat == StatusError || s.durationMS >= 5000 }

// Record writes one completed span into the ring buffer, overwriting the oldest slot when full.
func (r *Ring) Record(s Span) {
	if r == nil || len(r.slots) == 0 || (s.stat == StatusOK && s.durationMS < 1000 && IsHeartbeatSpan(s)) {
		return
	}
	r.mu.Lock()
	capN := uint64(len(r.slots))
	idx := r.head % capN
	// Move exceptional spans on overwrite so each record lives in exactly one buffer.
	if r.count == len(r.slots) {
		old := r.slots[idx]
		if exceptional(old) {
			if len(r.samples) < sampleCapacity {
				r.samples = append(r.samples, old)
			} else {
				r.samples[r.nextSample] = old
				r.nextSample = (r.nextSample + 1) % sampleCapacity
			}
		}
	}
	r.slots[idx] = s
	r.head++
	if r.count < len(r.slots) {
		r.count++
	} else {
		r.evicted++
	}
	if r.log != nil && exceptional(s) {
		select {
		case r.log.queue <- s:
		default: // Never stall the request on disk pressure.
		}
	}
	r.mu.Unlock()
}

// Query returns up to limit spans matching id (either exact trace_id or exact lineage_id),
// ordered chronologically by started_at (tie-broken by span_id). When id is empty, it returns
// up to limit newest spans and reports whether more spans existed in the ring beyond limit.
func (r *Ring) Query(id string, limit int) ([]Span, bool) {
	spans, truncated, _, _ := r.QueryWithCoverage(id, limit)
	return spans, truncated
}

// QueryWithCoverage also reports the earliest retained start and the number of
// records lost from both buffers. Neither implies that a particular ID was lost.
func (r *Ring) QueryWithCoverage(id string, limit int) ([]Span, bool, *time.Time, uint64) {
	return r.QueryFiltered(id, limit, QueryFilter{})
}

// QueryFilter narrows trace queries before applying the result limit.
type QueryFilter buswire.TraceQueryFilter

// Matches also lets callers filter replies from peers that ignore new fields.
func (f QueryFilter) Matches(id, component, method, status string, durationMS int64) bool {
	return (!f.ErrorsOnly || status == StatusError.String()) && durationMS >= f.MinDurationMS &&
		(id != "" || f.IncludeHealth || !isHeartbeat(component, method))
}

// QueryFiltered merges retained samples with live spans. Coverage is independent of filters.
func (r *Ring) QueryFiltered(id string, limit int, filter QueryFilter) ([]Span, bool, *time.Time, uint64) {
	if r == nil {
		return nil, false, nil, 0
	}
	id = strings.TrimSpace(id)
	r.mu.RLock()
	var earliest *time.Time
	var matches []Span
	seen := make(map[[2]string]struct{})
	visit := func(s Span) {
		if earliest == nil {
			earliest = new(s.startedAt)
		} else if s.startedAt.Before(*earliest) {
			*earliest = s.startedAt
		}
		if id != "" && s.trace != id && s.lineage != id || !filter.Matches(id, s.component, s.method, s.stat.String(), s.durationMS) {
			return
		}
		key := [2]string{s.trace, s.span}
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			matches = append(matches, s)
		}
	}
	r.forEachLocked(visit)
	for _, s := range r.samples {
		visit(s)
	}
	lost := r.evicted - uint64(len(r.samples))
	log := r.log
	r.mu.RUnlock()
	if log != nil {
		log.read(visit)
	}
	sortSpansChronological(matches)
	if id == "" {
		limit = clampQueryLimit(limit, DefaultRecentLimit)
		slices.Reverse(matches)
	} else {
		limit = clampQueryLimit(limit, DefaultQueryLimit)
	}
	if len(matches) > limit {
		return matches[:limit:limit], true, earliest, lost
	}
	return matches, false, earliest, lost
}

// Recent returns up to limit of the most recently recorded spans, newest first.
func (r *Ring) Recent(limit int) []Span {
	if r == nil {
		return nil
	}
	limit = clampQueryLimit(limit, DefaultRecentLimit)
	r.mu.RLock()
	out := r.recentLocked(limit)
	r.mu.RUnlock()
	return out
}

func (r *Ring) recentLocked(limit int) []Span {
	n := min(r.count, limit)
	out := make([]Span, 0, n)
	capN := uint64(len(r.slots))
	for i := 0; i < n; i++ {
		idx := (r.head - 1 - uint64(i)) % capN
		out = append(out, r.slots[idx])
	}
	return out
}

// Stats returns the primary ring's capacity, current stored span count, and total evicted spans.
func (r *Ring) Stats() (capacity, count int, evicted uint64) {
	if r == nil {
		return 0, 0, 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.slots), r.count, r.evicted
}

// forEachLocked visits every currently retained span from oldest to newest. Caller holds r.mu.RLock.
func (r *Ring) forEachLocked(fn func(Span)) {
	if r.count == 0 || len(r.slots) == 0 {
		return
	}
	capN := uint64(len(r.slots))
	start := r.head - uint64(r.count)
	for i := uint64(0); i < uint64(r.count); i++ {
		fn(r.slots[(start+i)%capN])
	}
}

func clampQueryLimit(limit, def int) int {
	if limit <= 0 {
		return def
	}
	if limit > MaxQueryLimit {
		return MaxQueryLimit
	}
	return limit
}

func sortSpansChronological(spans []Span) {
	slices.SortFunc(spans, func(a, b Span) int {
		return cmp.Or(
			a.startedAt.Compare(b.startedAt),
			strings.Compare(a.trace, b.trace),
			strings.Compare(a.span, b.span),
			strings.Compare(a.proc.name, b.proc.name),
		)
	})
}

// StartSpan begins a bounded span under parentTP (or active context if empty), auto-generating a fresh
// trace and lineage if neither carries one. The returned end callback is idempotent and records the span
// into ring (or Default() when ring is nil).
func StartSpan(ctx context.Context, ring *Ring, proc Process, instance, component, method, parentTP, lineage string, tags ...Tag) (context.Context, func(err error, errCode string, extraTags ...Tag)) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ring == nil {
		ring = Default()
	}
	var traceID, parentSpanID string
	var flags byte = 1
	if tid, pid, fl, ok := ParseTraceparent(parentTP); ok {
		traceID, parentSpanID, flags = tid, pid, fl|1
	} else if cur, ok := FromContext(ctx); ok {
		traceID, parentSpanID, flags = cur.trace, cur.span, cur.flags|1
	} else {
		traceID = newTraceID()
	}

	lin := ""
	switch {
	case ValidLineageID(lineage):
		lin = lineage
	case ValidLineageID(LineageOf(ctx)):
		lin = LineageOf(ctx)
	default:
		lin = defaultLineageID(traceID)
	}

	spanID := newSpanID()
	tc := TraceContext{trace: traceID, span: spanID, parent: parentSpanID, lineage: lin, flags: flags}
	outCtx := context.WithValue(WithContext(ctx, tc), spanScopeKey{}, spanScope{ring: ring, proc: proc, instance: instance})
	started := time.Now().UTC()
	baseTags := append([]Tag(nil), tags...)
	var ended atomic.Bool

	return outCtx, func(err error, errCode string, extraTags ...Tag) {
		if !ended.CompareAndSwap(false, true) {
			return
		}
		allTags := baseTags
		if len(extraTags) > 0 {
			allTags = append(allTags, extraTags...)
		}
		dur := max(0, time.Since(started).Milliseconds())
		ring.Record(NewSpan(traceID, spanID, parentSpanID, lin, nil, proc, instance, component, method, started, dur, statusFromErr(err), errCode, allTags))
	}
}

// StartLinkedSpan begins a fresh bounded span with its own new trace_id and span_id, linked back to
// triggering spans via links while preserving the shared causal lineage_id. Use this for asynchronous
// hops and long-lived workflows so no single span stays open across minutes or hours.
func StartLinkedSpan(ctx context.Context, ring *Ring, proc Process, instance, component, method string, links []Link, lineage string, tags ...Tag) (context.Context, func(err error, errCode string, extraTags ...Tag)) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ring == nil {
		ring = Default()
	}
	traceID := newTraceID()
	spanID := newSpanID()
	lin := ""
	switch {
	case ValidLineageID(lineage):
		lin = lineage
	case ValidLineageID(LineageOf(ctx)):
		lin = LineageOf(ctx)
	default:
		lin = defaultLineageID(traceID)
	}
	cleanLinks := append([]Link(nil), links...)
	if len(cleanLinks) == 0 {
		if cur, ok := FromContext(ctx); ok {
			cleanLinks = append(cleanLinks, Link{trace: cur.trace, span: cur.span})
		}
	}
	tc := TraceContext{trace: traceID, span: spanID, lineage: lin, flags: 1}
	outCtx := context.WithValue(WithContext(ctx, tc), spanScopeKey{}, spanScope{ring: ring, proc: proc, instance: instance})
	started := time.Now().UTC()
	baseTags := append([]Tag(nil), tags...)
	var ended atomic.Bool

	return outCtx, func(err error, errCode string, extraTags ...Tag) {
		if !ended.CompareAndSwap(false, true) {
			return
		}
		allTags := baseTags
		if len(extraTags) > 0 {
			allTags = append(allTags, extraTags...)
		}
		dur := max(0, time.Since(started).Milliseconds())
		ring.Record(NewSpan(traceID, spanID, "", lin, cleanLinks, proc, instance, component, method, started, dur, statusFromErr(err), errCode, allTags))
	}
}

// HasActiveSpan reports whether ctx carries an active StartSpan or StartLinkedSpan scope.
func HasActiveSpan(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	scope, ok := ctx.Value(spanScopeKey{}).(spanScope)
	return ok && scope.ring != nil
}

// StartChildSpan starts a child span under the active StartSpan or StartLinkedSpan on ctx,
// writing to the same ring, process, and instance. When ctx carries no active span scope,
// it returns (ctx, nil) with no allocation and no ring lock. The returned callback is idempotent.
func StartChildSpan(ctx context.Context, component, method string, tags ...Tag) (context.Context, func(err error, errCode string, extraTags ...Tag)) {
	return startChildSpan(ctx, component, method, true, tags...)
}

// StartChildLeafSpan starts a leaf child span under the active StartSpan or StartLinkedSpan on ctx
// without allocating a child context. Use it for leaf timings such as lock waits that carry no nested spans.
func StartChildLeafSpan(ctx context.Context, component, method string, tags ...Tag) func(err error, errCode string, extraTags ...Tag) {
	_, end := startChildSpan(ctx, component, method, false, tags...)
	return end
}

func startChildSpan(ctx context.Context, component, method string, withChildCtx bool, tags ...Tag) (context.Context, func(err error, errCode string, extraTags ...Tag)) {
	if ctx == nil {
		return nil, nil
	}
	scope, ok := ctx.Value(spanScopeKey{}).(spanScope)
	if !ok || scope.ring == nil {
		return ctx, nil
	}
	cur, ok := FromContext(ctx)
	if !ok {
		return ctx, nil
	}
	spanID := newSpanID()
	outCtx := ctx
	if withChildCtx {
		tc := TraceContext{
			trace:   cur.trace,
			span:    spanID,
			parent:  cur.span,
			lineage: cur.lineage,
			flags:   cur.flags | 1,
		}
		outCtx = context.WithValue(ctx, traceContextKey{}, tc)
	}
	started := time.Now().UTC()
	var baseTags []Tag
	if len(tags) > 0 {
		baseTags = append([]Tag(nil), tags...)
	}
	var ended atomic.Bool
	return outCtx, func(err error, errCode string, extraTags ...Tag) {
		if !ended.CompareAndSwap(false, true) {
			return
		}
		allTags := baseTags
		if len(extraTags) > 0 {
			if len(allTags) == 0 {
				allTags = extraTags
			} else {
				allTags = append(allTags, extraTags...)
			}
		}
		dur := max(0, time.Since(started).Milliseconds())
		scope.ring.Record(NewSpan(cur.trace, spanID, cur.span, cur.lineage, nil, scope.proc, scope.instance, component, method, started, dur, statusFromErr(err), errCode, allTags))
	}
}
