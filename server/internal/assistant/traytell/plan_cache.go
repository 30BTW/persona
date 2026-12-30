// Task-plan projections are cached by a process-wide write generation.
// Successful writes invalidate every owner, so a later read can never reuse the previous generation.
package traytell

import (
	"context"
	"errors"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	maxOwners = 8
	maxPlans  = 8192
	// maxAge bounds how long an entry can outlive a plan write made by another process or path that
	// did not call Invalidate. Writes in this process still invalidate at once.
	maxAge = 2 * time.Minute
)

var (
	generation       atomic.Uint64
	now              = time.Now
	errFlightAborted = errors.New("plan cache flight aborted")
)

// Invalidate advances the plan generation after a successful plan write or store replacement.
func Invalidate() { generation.Add(1) }

type flightKey struct {
	role db.PoolRole
	id   string
}

// flightRole groups callers by the database pool bulkhead they borrow from so a foreground request
// never joins and waits behind a background-pool read.
func flightRole(ctx context.Context) db.PoolRole {
	if r := db.PoolRoleFromContext(ctx); r != db.PoolPrimary {
		return r
	}
	return db.PoolForeground
}

type keyFlight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	ids      []string
	active   int
	finished bool
	values   any
	err      error
}

type historyFlight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	limit    int
	since    time.Time
	active   int
	finished bool
	values   any
	err      error
}

type ownerEntry struct {
	used           uint64
	rev            uint64
	born           time.Time
	plans          map[string]any
	planFlights    map[flightKey]*keyFlight
	bindings       map[string]any
	bindingFlights map[flightKey]*keyFlight
	history        historyEntry
	historyFlights map[db.PoolRole]*historyFlight
}

type historyEntry struct {
	dirty  map[string]bool
	bytes  int
	valid  bool
	limit  int
	since  time.Time
	values any
}

var cache = struct {
	sync.Mutex
	tick   uint64
	owners map[any]*ownerEntry
}{owners: map[any]*ownerEntry{}}

// owner must be a stable comparable identity, normally the manager pointer.
func ownerLocked(owner any, rev uint64) *ownerEntry {
	cache.tick++
	entry := cache.owners[owner]
	if entry == nil {
		if len(cache.owners) >= maxOwners {
			var oldest any
			var used uint64 = ^uint64(0)
			for candidate, item := range cache.owners {
				if item.used < used {
					oldest, used = candidate, item.used
				}
			}
			delete(cache.owners, oldest)
		}
		entry = &ownerEntry{}
		cache.owners[owner] = entry
	}
	entry.used = cache.tick
	if at := now(); entry.rev != rev || at.Sub(entry.born) > maxAge || at.Before(entry.born) {
		entry.rev, entry.born = rev, at
		entry.plans, entry.planFlights = nil, nil
		entry.bindings, entry.bindingFlights = nil, nil
		entry.history, entry.historyFlights = historyEntry{}, nil
	}
	return entry
}

// uniqueIDs returns deduplicated ids preserving first-seen order.
func uniqueIDs(ids []string) []string {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	return unique
}

func storeKeyedValues[V any](values map[string]any, ids []string, loaded map[string]V) map[string]any {
	if len(values)+len(ids) > maxPlans {
		values = nil
	}
	if values == nil {
		values = map[string]any{}
	}
	for _, id := range ids {
		values[id] = loaded[id]
	}
	return values
}

func leaveKeyFlightLocked(owner any, rev uint64, role db.PoolRole, fl *keyFlight,
	getMaps func(*ownerEntry) (map[string]any, map[flightKey]*keyFlight),
) context.CancelFunc {
	if fl == nil || fl.finished {
		return nil
	}
	fl.active--
	if fl.active > 0 {
		return nil
	}
	if entry := cache.owners[owner]; entry != nil && entry.rev == rev {
		_, flights := getMaps(entry)
		for _, id := range fl.ids {
			k := flightKey{role: role, id: id}
			if flights[k] == fl {
				delete(flights, k)
			}
		}
	}
	return fl.cancel
}

func leaveKeyFlights(owner any, rev uint64, role db.PoolRole,
	getMaps func(*ownerEntry) (map[string]any, map[flightKey]*keyFlight),
	ownFlight *keyFlight, waitFlights []*keyFlight,
) {
	var cancels []context.CancelFunc
	cache.Lock()
	if c := leaveKeyFlightLocked(owner, rev, role, ownFlight, getMaps); c != nil {
		cancels = append(cancels, c)
	}
	for _, fl := range waitFlights {
		if c := leaveKeyFlightLocked(owner, rev, role, fl, getMaps); c != nil {
			cancels = append(cancels, c)
		}
	}
	cache.Unlock()
	for _, c := range cancels {
		c()
	}
}

// loadKeyed implements generation-cached, pool-role-isolated singleflight batch lookup for keyed entries.
func loadKeyed[V any](ctx context.Context, owner any, ids []string,
	getMaps func(*ownerEntry) (map[string]any, map[flightKey]*keyFlight),
	setMaps func(*ownerEntry, map[string]any, map[flightKey]*keyFlight),
	loader func(context.Context, []string) (map[string]V, error),
) (map[string]V, error) {
	if len(ids) == 0 {
		return map[string]V{}, nil
	}
	unique := uniqueIDs(ids)
	role := flightRole(ctx)
	for attempt := 0; attempt < 3; attempt++ {
		out, retry, err := loadKeyedAttempt(ctx, owner, unique, role, getMaps, setMaps, loader)
		if err != nil {
			return nil, err
		}
		if !retry {
			return out, nil
		}
	}
	return loader(ctx, unique) // repeated writes: a complete uncached read is still never a mixed answer
}

func loadKeyedAttempt[V any](ctx context.Context, owner any, unique []string, role db.PoolRole,
	getMaps func(*ownerEntry) (map[string]any, map[flightKey]*keyFlight),
	setMaps func(*ownerEntry, map[string]any, map[flightKey]*keyFlight),
	loader func(context.Context, []string) (map[string]V, error),
) (map[string]V, bool, error) {
	out := make(map[string]V, len(unique))
	var rev uint64
	var toLoad []string
	var ownFlight *keyFlight
	var flightCtx context.Context
	var waitFlights []*keyFlight
	waitByID := map[string]*keyFlight{}

	cache.Lock()
	rev = generation.Load()
	entry := ownerLocked(owner, rev)
	values, flights := getMaps(entry)
	seenFlight := map[*keyFlight]bool{}
	for _, id := range unique {
		if cached, ok := values[id]; ok {
			if value, ok := cached.(V); ok {
				out[id] = value
				continue
			}
		}
		if fl := flights[flightKey{role: role, id: id}]; fl != nil {
			waitByID[id] = fl
			if !seenFlight[fl] {
				seenFlight[fl] = true
				fl.active++
				waitFlights = append(waitFlights, fl)
			}
			continue
		}
		toLoad = append(toLoad, id)
	}
	if len(toLoad) > 0 {
		if err := ctx.Err(); err != nil {
			var cancels []context.CancelFunc
			for _, fl := range waitFlights {
				if c := leaveKeyFlightLocked(owner, rev, role, fl, getMaps); c != nil {
					cancels = append(cancels, c)
				}
			}
			cache.Unlock()
			for _, c := range cancels {
				c()
			}
			return nil, false, err
		}
		if flights == nil {
			flights = map[flightKey]*keyFlight{}
			setMaps(entry, values, flights)
		}
		var flightCancel context.CancelFunc
		flightCtx, flightCancel = context.WithCancel(context.WithoutCancel(ctx))
		ownFlight = &keyFlight{done: make(chan struct{}), cancel: flightCancel, ids: toLoad, active: 1}
		for _, id := range toLoad {
			flights[flightKey{role: role, id: id}] = ownFlight
		}
	}
	cache.Unlock()

	if len(toLoad) == 0 && len(waitFlights) == 0 {
		return out, false, nil
	}

	joined := waitFlights
	defer func() {
		if len(joined) > 0 {
			leaveKeyFlights(owner, rev, role, getMaps, nil, joined)
		}
	}()

	var loaded map[string]V
	if ownFlight != nil {
		var loadErr error
		loaded, loadErr = runKeyFlight(ctx, flightCtx, owner, rev, role, toLoad, ownFlight, getMaps, setMaps, loader)
		if loadErr != nil {
			return nil, false, loadErr
		}
	}

	for i, fl := range waitFlights {
		select {
		case <-fl.done:
			joined = waitFlights[i+1:]
		case <-ctx.Done():
			joined = waitFlights[i:]
			return nil, false, ctx.Err()
		}
	}
	joined = nil

	for _, id := range toLoad {
		out[id] = loaded[id]
	}

	var failedIDs []string
	mismatch := false
	for _, id := range unique {
		fl := waitByID[id]
		if fl == nil {
			continue
		}
		if fl.err != nil {
			failedIDs = append(failedIDs, id)
			continue
		}
		vals, ok := fl.values.(map[string]V)
		if !ok {
			mismatch = true
			continue
		}
		out[id] = vals[id]
	}

	// A waiter whose leader failed reads once itself rather than inheriting the leader's error.
	if len(failedIDs) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		retried, err := loader(ctx, failedIDs)
		if err != nil {
			return nil, false, err
		}
		cache.Lock()
		if entry := cache.owners[owner]; entry != nil && entry.rev == rev && generation.Load() == rev {
			values, flights := getMaps(entry)
			setMaps(entry, storeKeyedValues(values, failedIDs, retried), flights)
		}
		cache.Unlock()
		for _, id := range failedIDs {
			out[id] = retried[id]
		}
	}

	if mismatch || generation.Load() != rev {
		return nil, true, nil // never mix cached hits from one generation with a load from another
	}
	return out, false, nil
}

func runKeyFlight[V any](callerCtx, flightCtx context.Context, owner any, rev uint64, role db.PoolRole, toLoad []string, ownFlight *keyFlight,
	getMaps func(*ownerEntry) (map[string]any, map[flightKey]*keyFlight),
	setMaps func(*ownerEntry, map[string]any, map[flightKey]*keyFlight),
	loader func(context.Context, []string) (map[string]V, error),
) (loaded map[string]V, loadErr error) {
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-callerCtx.Done():
			leaveKeyFlights(owner, rev, role, getMaps, ownFlight, nil)
		case <-stopWatch:
		}
	}()
	completed := false
	defer func() {
		cache.Lock()
		if entry := cache.owners[owner]; entry != nil && entry.rev == rev {
			values, flights := getMaps(entry)
			for _, id := range toLoad {
				k := flightKey{role: role, id: id}
				if flights[k] == ownFlight {
					delete(flights, k)
				}
			}
			if completed && loadErr == nil && generation.Load() == rev {
				setMaps(entry, storeKeyedValues(values, toLoad, loaded), flights)
			}
		}
		ownFlight.finished = true
		if !completed {
			ownFlight.err = errFlightAborted
		} else {
			ownFlight.values, ownFlight.err = loaded, loadErr
		}
		cache.Unlock()
		close(stopWatch)
		<-watchDone
		ownFlight.cancel()
		close(ownFlight.done)
	}()
	loaded, loadErr = loader(flightCtx, toLoad)
	completed = true
	if loadErr != nil && callerCtx.Err() != nil {
		return nil, callerCtx.Err()
	}
	return loaded, loadErr
}

// Map answers every requested id, including nil for an absent plan. The loader reads only ids not
// already cached, coalescing concurrent misses per pool role. Returned values are read-only; the result map itself is owned by the caller.
func Map[T any](ctx context.Context, owner any, ids []string, loader func(context.Context, []string) (map[string]*T, error)) (map[string]*T, error) {
	return loadKeyed(ctx, owner, ids,
		func(e *ownerEntry) (map[string]any, map[flightKey]*keyFlight) { return e.plans, e.planFlights },
		func(e *ownerEntry, v map[string]any, f map[flightKey]*keyFlight) { e.plans, e.planFlights = v, f },
		loader)
}

// Bindings answers every requested todo id with the started plans that bind it (empty when none), using the process
// generation cache and coalescing concurrent misses per pool role. Returned slices and plans are read-only.
func Bindings[T any](ctx context.Context, owner any, ids []string, loader func(context.Context, []string) (map[string][]*T, error)) (map[string][]*T, error) {
	return loadKeyed(ctx, owner, ids,
		func(e *ownerEntry) (map[string]any, map[flightKey]*keyFlight) { return e.bindings, e.bindingFlights },
		func(e *ownerEntry, v map[string]any, f map[flightKey]*keyFlight) { e.bindings, e.bindingFlights = v, f },
		loader)
}

func leaveHistoryFlight(owner any, rev uint64, role db.PoolRole, fl *historyFlight) {
	var cancel context.CancelFunc
	cache.Lock()
	if fl != nil && !fl.finished {
		fl.active--
		if fl.active == 0 {
			if entry := cache.owners[owner]; entry != nil && entry.rev == rev && entry.historyFlights[role] == fl {
				delete(entry.historyFlights, role)
			}
			cancel = fl.cancel
		}
	}
	cache.Unlock()
	if cancel != nil {
		cancel()
	}
}

// History returns plans whose selected activity timestamp is at or after since, oldest first, capped to the newest
// limit rows. Concurrent cold callers of the same pool role coalesce onto one load.
// A cache entry made at an earlier cutoff remains useful as time advances: expired rows are removed
// without another store read. A later cutoff never satisfies a request for an earlier one.
func History[T any](ctx context.Context, owner any, since time.Time, limit int,
	loader func(context.Context, time.Time) ([]*T, error), created func(*T) time.Time, id func(*T) string,
) ([]*T, error) {
	since = since.Round(0)
	role := flightRole(ctx)
	for attempt := 0; attempt < 3; attempt++ {
		cache.Lock()
		rev := generation.Load()
		entry := ownerLocked(owner, rev)
		if entry.history.valid && len(entry.history.dirty) == 0 && entry.history.limit == limit && !entry.history.since.After(since) {
			if values, ok := entry.history.values.([]*T); ok {
				out := historyWindow(values, since, limit, created)
				cache.Unlock()
				return out, nil
			}
		}
		if fl := entry.historyFlights[role]; fl != nil && fl.limit == limit && !fl.since.After(since) {
			fl.active++
			cache.Unlock()
			select {
			case <-fl.done:
			case <-ctx.Done():
				leaveHistoryFlight(owner, rev, role, fl)
				return nil, ctx.Err()
			}
			if fl.err != nil {
				// Waiter whose leader failed reads once itself rather than inheriting the leader's error.
				raw, err := loader(ctx, since)
				if err != nil {
					return nil, err
				}
				loaded := normalizeHistory(raw, since, limit, created, id)
				cache.Lock()
				if generation.Load() == rev {
					e := ownerLocked(owner, rev)
					if len(e.history.dirty) > 0 || !e.history.valid || e.history.limit != limit || e.history.since.After(since) {
						e.rememberHistory(limit, since, loaded)
					}
				}
				cache.Unlock()
				return slices.Clone(loaded), nil
			}
			if values, ok := fl.values.([]*T); ok {
				return historyWindow(values, since, limit, created), nil
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			cache.Unlock()
			return nil, err
		}
		flightCtx, flightCancel := context.WithCancel(context.WithoutCancel(ctx))
		fl := &historyFlight{done: make(chan struct{}), cancel: flightCancel, limit: limit, since: since, active: 1}
		if entry.historyFlights == nil {
			entry.historyFlights = map[db.PoolRole]*historyFlight{}
		}
		entry.historyFlights[role] = fl
		cache.Unlock()

		loaded, err := runHistoryFlight(ctx, flightCtx, owner, rev, role, since, limit, fl, loader, created, id)
		if err != nil {
			return nil, err
		}
		return slices.Clone(loaded), nil
	}
	loaded, err := loader(ctx, since)
	if err != nil {
		return nil, err
	}
	return normalizeHistory(loaded, since, limit, created, id), nil
}

func runHistoryFlight[T any](callerCtx, flightCtx context.Context, owner any, rev uint64, role db.PoolRole, since time.Time, limit int, fl *historyFlight,
	loader func(context.Context, time.Time) ([]*T, error), created func(*T) time.Time, id func(*T) string,
) (loaded []*T, loadErr error) {
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-callerCtx.Done():
			leaveHistoryFlight(owner, rev, role, fl)
		case <-stopWatch:
		}
	}()
	completed := false
	defer func() {
		cache.Lock()
		if entry := cache.owners[owner]; entry != nil && entry.rev == rev {
			if entry.historyFlights[role] == fl {
				delete(entry.historyFlights, role)
			}
			if completed && loadErr == nil && generation.Load() == rev {
				if len(entry.history.dirty) > 0 || !entry.history.valid || entry.history.limit != limit || entry.history.since.After(since) {
					entry.rememberHistory(limit, since, loaded)
				}
			}
		}
		fl.finished = true
		if !completed {
			fl.err = errFlightAborted
		} else {
			fl.values, fl.err = loaded, loadErr
		}
		cache.Unlock()
		close(stopWatch)
		<-watchDone
		fl.cancel()
		close(fl.done)
	}()
	raw, err := loader(flightCtx, since)
	if err != nil {
		loadErr = err
		completed = true
		if callerCtx.Err() != nil {
			return nil, callerCtx.Err()
		}
		return nil, err
	}
	loaded = normalizeHistory(raw, since, limit, created, id)
	completed = true
	return loaded, nil
}

func normalizeHistory[T any](loaded []*T, since time.Time, limit int, created func(*T) time.Time, id func(*T) string) []*T {
	loaded = slices.Clone(loaded)
	sort.Slice(loaded, func(i, j int) bool {
		a, b := created(loaded[i]).Round(0), created(loaded[j]).Round(0)
		if !a.Equal(b) {
			return a.Before(b)
		}
		return id(loaded[i]) < id(loaded[j])
	})
	return historyWindow(loaded, since, limit, created)
}

func historyWindow[T any](values []*T, since time.Time, limit int, created func(*T) time.Time) []*T {
	start := sort.Search(len(values), func(i int) bool { return !created(values[i]).Round(0).Before(since) })
	if limit > 0 && len(values)-start > limit {
		start = len(values) - limit
	}
	return slices.Clone(values[start:])
}
