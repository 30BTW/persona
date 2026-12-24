package records

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// What is kept of closed tasks' details and of their briefs, by the size of the documents in the database; decoded they
// take about as much memory. The to-do list reads all of them at each build, so what does not fit is read again for each
// (docs/assistant/todos.md, "Older closed tasks"). To-dos' saved states have as much room again as the briefs (States).
const (
	todoHistoryBytes  = 32 << 20
	briefHistoryBytes = 8 << 20
)

var errHistoryFlightAborted = errors.New("history cache flight aborted")

type historyFlightKey struct {
	role db.PoolRole
	id   string
}

// historyFlightRole groups callers by the database pool bulkhead they borrow from so foreground requests
// never join and wait behind a background-pool read.
func historyFlightRole(ctx context.Context) db.PoolRole {
	if r := db.PoolRoleFromContext(ctx); r != db.PoolPrimary {
		return r
	}
	return db.PoolForeground
}

type historyFlight[T any] struct {
	done     chan struct{}
	cancel   context.CancelFunc
	ids      []string
	active   int
	finished bool
	values   map[string]*T
	err      error
}

// historyCache keeps records as they were read, for as long as they hold: a closed record's details until it is written,
// when it moves into the live book, which wins over what is kept here, and a to-do's state until the database says that
// it changed. When they do not all fit, those read last stay; a read
// of more than fits keeps as much of it as there is room for and leaves what it used itself alone, so the same large
// read finds the same part here the next time.
type historyCache[T any] struct {
	mu       sync.Mutex
	limit    int
	kept     map[string]*keptRecord[T]
	inflight map[historyFlightKey]*historyFlight[T]
	bytes    int
	reads    uint64
}

type keptRecord[T any] struct {
	value *T
	bytes int
	read  uint64 // the last read that used it
}

// keepRecord hands a loader's record over: its id, its value and its stored size.
type keepRecord[T any] func(id string, value *T, bytes int)

func (h *historyCache[T]) leaveFlightLocked(role db.PoolRole, fl *historyFlight[T]) context.CancelFunc {
	if fl == nil || fl.finished {
		return nil
	}
	fl.active--
	if fl.active > 0 {
		return nil
	}
	for _, id := range fl.ids {
		k := historyFlightKey{role: role, id: id}
		if h.inflight[k] == fl {
			delete(h.inflight, k)
		}
	}
	return fl.cancel
}

func (h *historyCache[T]) leaveFlights(role db.PoolRole, ownFlight *historyFlight[T], waitFlights []*historyFlight[T]) {
	var cancels []context.CancelFunc
	h.mu.Lock()
	if c := h.leaveFlightLocked(role, ownFlight); c != nil {
		cancels = append(cancels, c)
	}
	for _, fl := range waitFlights {
		if c := h.leaveFlightLocked(role, fl); c != nil {
			cancels = append(cancels, c)
		}
	}
	h.mu.Unlock()
	for _, c := range cancels {
		c()
	}
}

// fetch answers the records of ids, those not kept through load. keep is false for a read whose answer may never be
// committed: it uses what is here and adds nothing. Concurrent keep=true misses coalesce per pool role.
func (h *historyCache[T]) fetch(ctx context.Context, ids []string, keep bool, load func(context.Context, []string, keepRecord[T]) error) (map[string]*T, error) {
	out := make(map[string]*T, len(ids))
	role := historyFlightRole(ctx)
	var toLoad []string
	var ownFlight *historyFlight[T]
	var flightCtx context.Context
	var waitFlights []*historyFlight[T]
	waitByID := map[string]*historyFlight[T]{}

	h.mu.Lock()
	h.reads++
	read := h.reads
	seenMissing := make(map[string]bool)
	seenFlight := map[*historyFlight[T]]bool{}
	for _, id := range ids {
		if k := h.kept[id]; k != nil {
			k.read = read
			out[id] = k.value
			continue
		}
		if seenMissing[id] {
			continue
		}
		seenMissing[id] = true
		if keep {
			if fl := h.inflight[historyFlightKey{role: role, id: id}]; fl != nil {
				waitByID[id] = fl
				if !seenFlight[fl] {
					seenFlight[fl] = true
					fl.active++
					waitFlights = append(waitFlights, fl)
				}
				continue
			}
		}
		toLoad = append(toLoad, id)
	}
	if keep && len(toLoad) > 0 {
		if err := ctx.Err(); err != nil {
			var cancels []context.CancelFunc
			for _, fl := range waitFlights {
				if c := h.leaveFlightLocked(role, fl); c != nil {
					cancels = append(cancels, c)
				}
			}
			h.mu.Unlock()
			for _, c := range cancels {
				c()
			}
			return nil, err
		}
		if h.inflight == nil {
			h.inflight = make(map[historyFlightKey]*historyFlight[T])
		}
		var flightCancel context.CancelFunc
		flightCtx, flightCancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		ownFlight = &historyFlight[T]{done: make(chan struct{}), cancel: flightCancel, ids: toLoad, active: 1}
		for _, id := range toLoad {
			h.inflight[historyFlightKey{role: role, id: id}] = ownFlight
		}
	}
	h.mu.Unlock()

	if len(toLoad) == 0 && len(waitFlights) == 0 {
		return out, nil
	}

	joined := waitFlights
	defer func() {
		if len(joined) > 0 {
			h.leaveFlights(role, nil, joined)
		}
	}()

	if len(toLoad) > 0 {
		if !keep {
			loaded, err := h.runDirectLoad(ctx, toLoad, false, read, load)
			if err != nil {
				return nil, err
			}
			for id, val := range loaded {
				out[id] = val
			}
			return out, nil
		}
		loaded, err := h.runFlightLoad(ctx, flightCtx, role, toLoad, read, ownFlight, load)
		if err != nil {
			return nil, err
		}
		for id, val := range loaded {
			out[id] = val
		}
	}

	for i, fl := range waitFlights {
		select {
		case <-fl.done:
			joined = waitFlights[i+1:]
		case <-ctx.Done():
			joined = waitFlights[i:]
			return nil, ctx.Err()
		}
	}
	joined = nil

	var failedIDs []string
	seenFailed := map[string]bool{}
	for _, id := range ids {
		fl := waitByID[id]
		if fl == nil {
			continue
		}
		if fl.err != nil {
			if !seenFailed[id] {
				seenFailed[id] = true
				failedIDs = append(failedIDs, id)
			}
			continue
		}
		if val, ok := fl.values[id]; ok {
			out[id] = val
		}
	}
	if len(failedIDs) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		retried, err := h.runDirectLoad(ctx, failedIDs, keep, read, load)
		if err != nil {
			return nil, err
		}
		for id, val := range retried {
			out[id] = val
		}
	}
	return out, nil
}

func (h *historyCache[T]) runDirectLoad(ctx context.Context, toLoad []string, keep bool, read uint64,
	load func(context.Context, []string, keepRecord[T]) error,
) (map[string]*T, error) {
	loadCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	loaded := make(map[string]*T, len(toLoad))
	sizes := make(map[string]int, len(toLoad))
	// A missing or malformed record is not handed over, and must not hide the rest of the list.
	if err := load(loadCtx, toLoad, func(id string, value *T, bytes int) { loaded[id], sizes[id] = value, bytes }); err != nil {
		return nil, err
	}
	if keep {
		h.admit(loaded, sizes, read)
	}
	return loaded, nil
}

func (h *historyCache[T]) runFlightLoad(callerCtx, flightCtx context.Context, role db.PoolRole, toLoad []string, read uint64, ownFlight *historyFlight[T],
	load func(context.Context, []string, keepRecord[T]) error,
) (loaded map[string]*T, loadErr error) {
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-callerCtx.Done():
			h.leaveFlights(role, ownFlight, nil)
		case <-stopWatch:
		}
	}()
	loaded = make(map[string]*T, len(toLoad))
	sizes := make(map[string]int, len(toLoad))
	completed := false
	defer func() {
		h.mu.Lock()
		for _, id := range toLoad {
			k := historyFlightKey{role: role, id: id}
			if h.inflight[k] == ownFlight {
				delete(h.inflight, k)
			}
		}
		ownFlight.finished = true
		if !completed {
			ownFlight.err = errHistoryFlightAborted
		} else {
			ownFlight.values, ownFlight.err = loaded, loadErr
		}
		h.mu.Unlock()
		close(stopWatch)
		<-watchDone
		ownFlight.cancel()
		close(ownFlight.done)
	}()
	// A missing or malformed record is not handed over, and must not hide the rest of the list.
	if err := load(flightCtx, toLoad, func(id string, value *T, bytes int) { loaded[id], sizes[id] = value, bytes }); err != nil {
		loadErr = err
		completed = true
		if callerCtx.Err() != nil {
			return nil, callerCtx.Err()
		}
		return nil, err
	}
	completed = true
	h.admit(loaded, sizes, read)
	return loaded, nil
}

// take answers the records of ids that are kept, the ids of the others, and the number of this read for admit.
func (h *historyCache[T]) take(ids []string) (out map[string]*T, missing []string, read uint64) {
	out = make(map[string]*T, len(ids))
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	for _, id := range ids {
		if k := h.kept[id]; k != nil {
			k.read = h.reads
			out[id] = k.value
		} else {
			missing = append(missing, id)
		}
	}
	return out, missing, h.reads
}

// admit keeps the loaded records of out that fit, in place of ones no read has used since read began.
func (h *historyCache[T]) admit(out map[string]*T, sizes map[string]int, read uint64) {
	if len(sizes) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.kept == nil {
		h.kept = make(map[string]*keptRecord[T])
	}
	var oldest []string // the ones that may go, the longest unused last; worked out when room is first needed
	sorted := false
	for id, size := range sizes {
		if k := h.kept[id]; k != nil { // another read brought it meanwhile
			out[id] = k.value
			continue
		}
		if h.bytes+size > h.limit && !sorted {
			sorted = true
			for other, k := range h.kept {
				if k.read < read {
					oldest = append(oldest, other)
				}
			}
			slices.SortFunc(oldest, func(a, b string) int { return cmp.Compare(h.kept[b].read, h.kept[a].read) })
		}
		for h.bytes+size > h.limit && size <= h.limit && len(oldest) > 0 {
			last := len(oldest) - 1
			h.dropLocked(oldest[last])
			oldest = oldest[:last]
		}
		if h.bytes+size > h.limit {
			continue
		}
		h.kept[id] = &keptRecord[T]{value: out[id], bytes: size, read: read}
		h.bytes += size
	}
}

// cached is the kept record of id, nil when it is not here.
func (h *historyCache[T]) cached(id string) *T {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := h.kept[id]
	if k == nil {
		return nil
	}
	h.reads++
	k.read = h.reads
	return k.value
}

// drop lets go of a record that no longer holds.
func (h *historyCache[T]) drop(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(id)
}

func (h *historyCache[T]) dropLocked(id string) {
	if k := h.kept[id]; k != nil {
		h.bytes -= k.bytes
		delete(h.kept, id)
	}
}
