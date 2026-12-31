package todolist

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/klauspost/compress/s2"
	"golang.org/x/sync/semaphore"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// Source checks both the process-local revisions and the committed store snapshot.
type Source struct {
	writes, moves uint64
	store         SourceStore
	scoped        bool
	list          string
	now           func() time.Time
	local         func() Version
}

func NewSource(store SourceStore, scoped bool, now func() time.Time, local func() Version) Source {
	return Source{store: store, scoped: scoped, now: now, local: local}
}

// WithList binds the telemetry list name (telemetry.ListTodos, ListTasks, ListBoard, ...)
// used for cache lookup and lock-wait spans on this source.
func (s Source) WithList(list string) Source {
	s.list = list
	return s
}

func (s Source) listName(ctx context.Context) string {
	if s.list != "" {
		return s.list
	}
	return telemetry.ListFromContext(ctx, telemetry.ListTodos)
}

// WithTaskChanges separates reads across a write or pending run change, even
// before the materialized view generation advances.
func (s Source) WithTaskChanges(writes, moves uint64) Source {
	s.writes, s.moves = writes, moves
	return s
}

// ValidatorSnapshot returns a deterministic revision key and committed store version for
// unscoped conditional GET validation. It returns ok=false when the request is extension-scoped.
func (s Source) ValidatorSnapshot(ctx context.Context) (key, storeVer string, ok bool, err error) {
	if s.scoped {
		return "", "", false, nil
	}
	v := s.local()
	if s.store != nil {
		v.store, err = s.store.TodoListSourceVersion(ctx)
		if err != nil {
			return "", "", false, err
		}
	}
	return v.validatorKey(), v.store, true, nil
}

func (s Source) version(ctx context.Context) (Version, error) {
	v := s.local()
	var err error
	v.store, err = s.store.TodoListSourceVersion(ctx)
	return v, err
}

const MaxResponseBytes = 32 << 20

type validity struct {
	version Version
	inputs  *Inputs
}

type Reply struct {
	validity
	status int
	header http.Header
	body   []byte
	packed bool
}

type captureWriter struct {
	parent http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

func (capture *captureWriter) Header() http.Header         { return capture.header }
func (capture *captureWriter) Unwrap() http.ResponseWriter { return capture.parent }
func (capture *captureWriter) WriteHeader(status int)      { capture.status = status }
func (capture *captureWriter) Write(body []byte) (int, error) {
	return capture.body.Write(body)
}

// Capturing reports whether conditional headers will be handled on replay.
func Capturing(w http.ResponseWriter) bool { _, ok := w.(*captureWriter); return ok }

func (r *Reply) Size() int { return len(r.body) }

// Large legacy lists often repeat brief and review text. Compress only for
// retention, keeping the original bytes for the first response and ETag.
// Bound both the encoding work and the size of any later decode.
func (r *Reply) forCache() *Reply {
	if len(r.body) <= MaxResponseBytes {
		return r
	}
	packed := s2.Encode(nil, r.body)
	if len(packed) > MaxResponseBytes {
		return nil
	}
	copy := *r
	// Encode reserves space for incompressible input. Do not retain that allocation.
	copy.body, copy.packed = bytes.Clone(packed), true
	return &copy
}

func (r *Reply) replay(req *http.Request) *Reply {
	if !r.packed || matches(req, r.header) {
		return r
	}
	body, err := s2.Decode(nil, r.body)
	if err != nil {
		return nil
	}
	copy := *r
	copy.body, copy.packed = body, false
	return &copy
}

// current returns the first guard that prevents reuse. Its order is the
// original cache decision order: absence and the cheap in-process versions, the projection
// deadline and checks, then the source-version read and its final stability checks.
//
// The result is a fixed todolist label, never the version, query or error. In particular,
// cold means no entry at lookup: the cache keeps no evicted query tombstone, so evictions
// are counted separately instead of being attributed to a later request whose key is gone.
func (s Source) current(ctx context.Context, cached *validity) string {
	var cachedVersion Version
	if cached != nil {
		cachedVersion = cached.version
	}
	latest := s.local()
	if reason := CheapVersionReason(cached != nil, cachedVersion, latest); reason != "" {
		return reason
	}
	if !cached.inputs.CurrentAt(s.now()) {
		return LookupDeadline
	}
	if reason := cached.inputs.InvalidReason(ctx); reason != "" {
		return reason
	}
	current, err := s.version(ctx)
	latest = s.local()
	if reason := CurrentLookupReason(err != nil, cached.version, current, latest, ctx.Err() == nil,
		cached.inputs.CurrentAt(s.now())); reason != "" {
		return reason
	}
	return LookupHit
}

// Serve captures a complete page before applying the caller's conditional headers. In a traced request the lookup
// (the cache, or the wait for another request's build of the same list: single flight) and the build are spans
// (telemetry.ListLookup, telemetry.ListPhase; #38442).
func (s Source) Serve(w http.ResponseWriter, r *http.Request, role string, tag bool, stats *CacheStats, logf func(string, ...any),
	begin func(context.Context) (*Reply, func(*Reply)), build func(http.ResponseWriter, context.Context)) {
	list := s.listName(r.Context())
	ctx := withRunDeadline(r.Context(), s.scoped || role == "extension")
	build = tracedBuild(list, build)
	if skip := CacheSkipReason(role, s.scoped, s.store != nil); skip != "" {
		build(w, ctx)
		if line := stats.RecordSkip(time.Now(), skip); line != "" {
			logf("%s", line)
		}
		return
	}
	ctx = s.withSharedWork(ctx)
	lookupCtx, looked := telemetry.ListLookupCtx(ctx, list)
	cached, finish := begin(lookupCtx)
	if finish == nil {
		looked(telemetry.LookupCancelled)
		return
	}
	var lookupReason, storeReason string
	var keep, response *Reply
	defer func() {
		if finish != nil {
			finish(keep)
		}
		line := stats.Record(time.Now(), lookupReason, storeReason)
		if line != "" {
			logf("%s", line)
		}
		if response != nil {
			WriteResponse(w, r, response.header, response.status, response.body)
		}
	}()
	var guard *validity
	if cached != nil {
		guard = &cached.validity
	}
	lookupReason = s.current(lookupCtx, guard)
	if lookupReason == LookupHit {
		if response = cached.replay(r); response != nil {
			looked(telemetry.LookupHit)
			storeReason = StoreReused
			keep = cached
			return
		}
		lookupReason = LookupUnknown
	}
	looked(telemetry.LookupBuilt)
	version, err := s.version(ctx)
	if err != nil {
		storeReason = StoreError
		finish(nil)
		finish = nil
		build(w, ctx)
		return
	}
	inputs := NewInputs(false)
	capture := &captureWriter{parent: w, header: make(http.Header)}
	build(capture, WithInputs(ctx, inputs))
	reply := &Reply{validity: validity{version: version, inputs: inputs}, status: capture.status, header: capture.header, body: capture.body.Bytes()}
	storeReason = ReplyStoreReason(reply.status, len(reply.body), 2*MaxResponseBytes, inputs.Incomplete(), ctx.Err() != nil)
	if storeReason == "" {
		after, afterErr := s.version(ctx)
		storeReason = BuildStoreReason(afterErr != nil, afterErr == nil && version == after, inputs.CurrentAt(s.now()))
	}
	if storeReason == StoreKept {
		keep = reply.forCache()
		if keep == nil {
			storeReason = StoreSize
		} else if tag {
			reply.header.Set("ETag", ETag(reply.body))
		}
	}
	response = reply
}

// keptLists is how many lists a Projection keeps, the ones read last. Keeping 16 variants lets
// concurrent tabs, filters, languages, and conversation scopes stay warm without thrashing the LRU.
const keptLists = 16

// A page flight already coalesces equivalent filters. Allow one unrelated
// scope or revision to make progress without fanning out unbounded scans.
const pageSlots = 2

// Projection keeps the lists of one view that were read last, each an immutable result for its query and language and
// shared by every filter, search and cursor of it. Concurrent reads coalesce per cache key while distinct keys build concurrently.
type Projection[T any] struct {
	flights    InFlight[pageReadKey, T]
	slots      *semaphore.Weighted
	cursorOnce sync.Once
	mu         sync.Mutex
	kept       []keptList[T] // the one read last is at the end
	cursors    *cursorSnapshotStore[T]
}

type pageReadKey struct {
	query         string
	language      i18n.Lang
	version       Version
	writes, moves uint64
}

type keptList[T any] struct {
	query    string
	language i18n.Lang
	guard    validity
	value    T
}

func (cache *Projection[T]) Read(ctx context.Context, s Source, query string, build func(context.Context) (T, error)) (T, error) {
	return cache.ReadMatching(ctx, s, query, nil, build)
}

// ReadMatching is Read with an optional predicate that a cached entry must satisfy to be reused
// (for example, requiring prebuilt waiting cards only when the caller asked for them).
// Identical keys coalesce via singleflight while distinct keys build concurrently up to pageSlots.
func (cache *Projection[T]) ReadMatching(ctx context.Context, s Source, query string, match func(T) bool, build func(context.Context) (T, error)) (T, error) {
	return cache.readPage(ctx, s, query, match, func(ctx, lookupCtx context.Context, onBuild func()) (T, error) {
		return cache.readMatching(ctx, lookupCtx, onBuild, s, query, match, build, 1)
	})
}

func (cache *Projection[T]) readMatching(ctx, lookupCtx context.Context, onBuild func(), s Source, query string, match func(T) bool, build func(context.Context) (T, error), weight int64) (T, error) {
	if s.scoped || s.store == nil {
		if onBuild != nil {
			onBuild()
		}
		return build(ctx)
	}
	listName := s.listName(ctx)
	if ctx.Value(sharedWorkKey{}) == nil {
		ctx = s.withSharedWork(ctx)
	}
	lang := i18n.From(ctx)
	same := func(k keptList[T]) bool { return k.query == query && k.language == lang }
	// Remove the entry before running its checks: a guard belongs to a
	// single reader. No cache lock spans callbacks or database work.
	now := s.local()
	endLock := telemetry.ListLock(lookupCtx, listName, "projection_cache")
	cache.mu.Lock()
	endLock()
	cache.kept = slices.DeleteFunc(cache.kept, func(k keptList[T]) bool { return CheapVersionReason(true, k.guard.version, now) != "" })
	i := slices.IndexFunc(cache.kept, same)
	var list keptList[T]
	if i >= 0 {
		list = cache.kept[i]
		cache.kept = slices.Delete(cache.kept, i, i+1)
	}
	cache.mu.Unlock()
	keep := func(k keptList[T]) {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		// Do not displace another flight's result if it finished first.
		if slices.ContainsFunc(cache.kept, same) {
			return
		}
		if len(cache.kept) == keptLists {
			cache.kept = slices.Delete(cache.kept, 0, 1)
		}
		cache.kept = append(cache.kept, k)
	}
	if i >= 0 && (match == nil || match(list.value)) && s.current(lookupCtx, &list.guard) == LookupHit {
		keep(list)
		return list.value, nil
	}
	cache.mu.Lock()
	if cache.slots == nil {
		cache.slots = semaphore.NewWeighted(pageSlots)
	}
	slots := cache.slots
	cache.mu.Unlock()
	endSlot := telemetry.ListLock(lookupCtx, listName, "projection_slot")
	if err := slots.Acquire(ctx, weight); err != nil {
		endSlot()
		var zero T
		return zero, err
	}
	endSlot()
	defer slots.Release(weight)
	if onBuild != nil {
		onBuild()
	}
	version, err := s.version(ctx)
	if err != nil {
		return build(ctx)
	}
	inputs := NewInputs(false)
	value, err := build(WithInputs(ctx, inputs))
	if err == nil && !inputs.Incomplete() && ctx.Err() == nil {
		after, readErr := s.version(ctx)
		if readErr == nil && version == after && inputs.CurrentAt(s.now()) {
			keep(keptList[T]{query, lang, validity{version: version, inputs: inputs}, value})
		}
	}
	return value, err
}

func (cache *Projection[T]) cursorStore() *cursorSnapshotStore[T] {
	// The store guards its own entries. A continuation need not wait for a live rebuild.
	cache.cursorOnce.Do(func() {
		cache.cursors = newCursorSnapshotStore[T](CursorSnapshotMaxEntries, CursorSnapshotMaxBytes, CursorSnapshotTTL)
	})
	return cache.cursors
}

// ReadCursor returns the pinned pagination snapshot bound to token when it is unexpired,
// matches the caller's query scope and language, and satisfies match. Scoped readers never hit.
func (cache *Projection[T]) ReadCursor(ctx context.Context, s Source, token, query string, match func(T) bool) (T, bool) {
	var zero T
	if s.scoped || token == "" {
		return zero, false
	}
	return cache.cursorStore().lookup(token, query, i18n.From(ctx), s.now(), match)
}

// PinCursor stores an immutable pagination snapshot under a bounded 30s, 4-entry, <6 MiB cache
// and returns its opaque token (or "" when scoped or over the byte budget).
func (cache *Projection[T]) PinCursor(ctx context.Context, s Source, query, dedup string, value T, sizeBytes int) string {
	if s.scoped {
		return ""
	}
	return cache.cursorStore().pin(query, i18n.From(ctx), dedup, value, sizeBytes, s.now())
}

// CursorStats returns the active entry count and retained byte total of the cursor snapshot store.
func (cache *Projection[T]) CursorStats(now time.Time) (int, int) {
	return cache.cursorStore().stats(now)
}

// ReadOrCursor serves continuation pages from a matching pinned cursor snapshot when available,
// otherwise reads via ReadMatching with a shared run deadline and returns a pin callback for NextCursor emission.
func (cache *Projection[T]) ReadOrCursor(
	ctx context.Context, s Source, token, query string,
	match func(T) bool, dedup func(T) string, size func(T) int,
	build func(context.Context) (T, error),
) (T, string, func(T) string, error) {
	if pinned, ok := cache.ReadCursor(ctx, s, token, query, match); ok {
		telemetry.ListLookup(ctx, s.listName(ctx))(telemetry.LookupHit)
		return pinned, token, nil, nil
	}
	if !s.scoped {
		ctx = WithRunDeadline(ctx)
	}
	read := func(ctx, lookupCtx context.Context, onBuild func()) (T, error) {
		return cache.readMatching(ctx, lookupCtx, onBuild, s, query, match, func(ctx context.Context) (T, error) {
			value, err := build(ctx)
			if err == nil && size(value) > CursorSnapshotMaxBytes {
				RejectInput(ctx)
			}
			return value, err
		}, 1)
	}
	val, err := cache.readPage(ctx, s, query, match, read)
	if err != nil {
		return val, "", nil, err
	}
	pin := func(v T) string { return cache.PinCursor(ctx, s, query, dedup(v), v, size(v)) }
	return val, "", pin, nil
}

// Share only overlapping reads of the same committed and local revisions. Even a
// snapshot too large to keep can serve concurrent filters. A more demanding
// reader (e.g. a search of archived notes) still checks the result before use.
func (cache *Projection[T]) readPage(ctx context.Context, s Source, query string, match func(T) bool, read func(ctx, lookupCtx context.Context, onBuild func()) (T, error)) (T, error) {
	listName := s.listName(ctx)
	if !s.scoped && s.store != nil {
		ctx = s.withSharedWork(ctx)
	}
	lookupCtx, looked := telemetry.ListLookupCtx(ctx, listName)
	traced := lookupCtx != ctx
	var onBuild func()
	if traced {
		ctx = telemetry.WithList(ctx, listName)
		onBuild = func() { looked(telemetry.LookupBuilt) }
	}
	finish := func(err error) {
		if !traced {
			return
		}
		if err != nil && ctx.Err() != nil {
			looked(telemetry.LookupCancelled)
			return
		}
		looked(telemetry.LookupHit)
	}
	if s.scoped || s.store == nil {
		val, err := read(ctx, lookupCtx, onBuild)
		finish(err)
		return val, err
	}
	version, err := s.version(lookupCtx)
	if err != nil {
		val, err := read(ctx, lookupCtx, onBuild)
		finish(err)
		return val, err
	}
	key := pageReadKey{query, i18n.From(ctx), version, s.writes, s.moves}
	value, shared, err := cache.flights.Do(ctx, key, func(flightCtx context.Context) (T, error) {
		return read(flightCtx, lookupCtx, onBuild)
	})
	if shared && err == nil && match != nil && !match(value) {
		value, err = read(ctx, lookupCtx, onBuild)
		finish(err)
		return value, err
	}
	finish(err)
	return value, err
}

// RunPhase executes fn inside telemetry.ListPhase(ctx, list, phase) with an unspecified row count.
func RunPhase[T any](ctx context.Context, list, phase string, fn func(context.Context) T) T {
	pctx, end := telemetry.ListPhase(ctx, list, phase)
	v := fn(pctx)
	end(-1)
	return v
}

// RunPhaseRows executes fn inside telemetry.ListPhase(ctx, list, phase) and records len(rows).
func RunPhaseRows[T any](ctx context.Context, list, phase string, fn func(context.Context) ([]T, error)) ([]T, error) {
	pctx, end := telemetry.ListPhase(ctx, list, phase)
	rows, err := fn(pctx)
	end(len(rows))
	return rows, err
}

// tracedBuild is build as the list's build span (telemetry.ListPhase): the phases it reads its rows in go under it.
func tracedBuild(list string, build func(http.ResponseWriter, context.Context)) func(http.ResponseWriter, context.Context) {
	return func(w http.ResponseWriter, ctx context.Context) {
		ctx, built := telemetry.ListPhase(ctx, list, telemetry.PhaseBuild)
		build(w, ctx)
		built(-1)
	}
}
