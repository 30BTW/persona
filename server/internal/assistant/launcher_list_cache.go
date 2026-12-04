package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

var (
	launcherListCacheTTL = time.Minute // matches the node's shell cache and models_quota.go's quotaFresh
	// Keep serving a recent answer while a slow node refreshes, and space out retries after failure (#22229).
	launcherListStaleMax   = 10 * time.Minute
	launcherListFailureTTL = 30 * time.Second
)

type launcherListCacheKey struct {
	machine string
	host    string
}

type launcherListEntry struct {
	raw         json.RawMessage
	at          time.Time
	connectedAt time.Time
}

type launcherListFailure struct {
	err         error
	at          time.Time
	connectedAt time.Time
}

type launcherListFlight struct {
	id         uint64
	gen        uint64
	allGen     uint64
	ver        uint64
	connAt     time.Time
	background bool // a stale read started this fetch, so it can finish without waiters
	waiters    int
	abandoned  bool
	cancel     context.CancelFunc
}

type launcherListCache struct {
	mu         sync.Mutex
	entries    map[launcherListCacheKey]launcherListEntry
	failures   map[launcherListCacheKey]launcherListFailure
	entryVer   map[launcherListCacheKey]uint64
	nextSeq    map[launcherListCacheKey]uint64
	storedSeq  map[launcherListCacheKey]uint64
	refreshing map[launcherListCacheKey]int
	gen        map[string]uint64
	allGen     uint64
	flights    map[launcherListCacheKey]*launcherListFlight
	nextFlight uint64
	group      singleflight.Group

	now           func() time.Time
	onFlightEnter func(launcherListCacheKey) // test hook: called after a caller enters singleflight
}

type launcherListReadOpts struct {
	host       string
	refresh    bool // explicit forced refresh: sends refresh:true, bypasses cache, backfills cache on success
	bypassRead bool // bypass cache without sending refresh:true (used by zshrc snapshot refresh)
	// retryFailed: a start's read (withLauncherStartRead). A remembered failure is not its answer: it asks the node
	// (or joins the fetch in flight), as a start is about to ask that computer anyway. A stale answer still serves.
	retryFailed bool
}

func (c *launcherListCache) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// getLocked returns a usable answer and whether it is stale.
func (c *launcherListCache) getLocked(key launcherListCacheKey, connAt time.Time) (raw json.RawMessage, stale bool) {
	if launcherListCacheTTL <= 0 {
		return nil, false
	}
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	age := c.nowTime().Sub(entry.at)
	if !entry.connectedAt.Equal(connAt) || age >= max(launcherListCacheTTL, launcherListStaleMax) {
		delete(c.entries, key)
		return nil, false
	}
	return entry.raw, age >= launcherListCacheTTL
}

func (c *launcherListCache) failureLocked(key launcherListCacheKey, connAt time.Time) error {
	failure, ok := c.failures[key]
	if !ok {
		return nil
	}
	if !failure.connectedAt.Equal(connAt) || c.nowTime().Sub(failure.at) >= launcherListFailureTTL {
		delete(c.failures, key)
		return nil
	}
	return failure.err
}

func (c *launcherListCache) storeFailureLocked(key launcherListCacheKey, connAt time.Time, err error) {
	if c.failures == nil {
		c.failures = map[launcherListCacheKey]launcherListFailure{}
	}
	c.failures[key] = launcherListFailure{err: err, at: c.nowTime(), connectedAt: connAt}
}

func (c *launcherListCache) allocSeqLocked(key launcherListCacheKey) uint64 {
	if c.nextSeq == nil {
		c.nextSeq = map[launcherListCacheKey]uint64{}
	}
	c.nextSeq[key]++
	return c.nextSeq[key]
}

func (c *launcherListCache) storeLocked(key launcherListCacheKey, raw json.RawMessage, connAt time.Time, seq uint64) {
	if launcherListCacheTTL <= 0 || !json.Valid(raw) {
		return
	}
	if seq <= c.storedSeq[key] {
		return
	}
	if c.entries == nil {
		c.entries = map[launcherListCacheKey]launcherListEntry{}
	}
	if c.entryVer == nil {
		c.entryVer = map[launcherListCacheKey]uint64{}
	}
	if c.storedSeq == nil {
		c.storedSeq = map[launcherListCacheKey]uint64{}
	}
	c.entries[key] = launcherListEntry{
		raw:         raw,
		at:          c.nowTime(),
		connectedAt: connAt,
	}
	c.entryVer[key]++
	c.storedSeq[key] = seq
	delete(c.failures, key)
	delete(c.flights, key)
}

func (c *launcherListCache) invalidate(machine string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if machine == "" {
		c.allGen++
		clear(c.entries)
		clear(c.failures)
		clear(c.flights)
		return
	}
	if c.gen == nil {
		c.gen = map[string]uint64{}
	}
	c.gen[machine]++
	for k := range c.entries {
		if k.machine == machine {
			delete(c.entries, k)
		}
	}
	for k := range c.failures {
		if k.machine == machine {
			delete(c.failures, k)
		}
	}
	for k := range c.flights {
		if k.machine == machine {
			delete(c.flights, k)
		}
	}
}

func (s *Service) invalidateLauncherListCache(machine string) {
	s.models.launcherLists.invalidate(machine)
	if machine != "" {
		if canon := s.canonical(machine); canon != "" && canon != machine {
			s.models.launcherLists.invalidate(canon)
		}
		if phys := s.physicalDevices(); phys != nil {
			if canon := phys.Canonical(machine); canon != "" && canon != machine {
				s.models.launcherLists.invalidate(canon)
			}
		}
	}
}

func (s *Service) deviceConnectedAt(machine string) time.Time {
	if s.devs == nil {
		return time.Time{}
	}
	return s.devs.ConnectedAt(machine)
}

func (s *Service) fetchLauncherListRaw(ctx context.Context, machine, host string, refresh bool) (json.RawMessage, error) {
	params := map[string]any{}
	if refresh {
		params["refresh"] = true
	}
	if host != "" {
		params["host"] = host
	}
	var raw json.RawMessage
	if err := s.call(ctx, machine, DeviceLaunchersList, params, &raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	return raw, nil
}

func unmarshalLauncherList(raw json.RawMessage, out any) error {
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type launcherListBudgetKey struct{}

// withLauncherListBudget bounds a launcher-list read by d, the time the computer has to answer. When that bound ends the
// wait, not a shorter deadline of the caller's own, and d is at least launcherSyncTimeout, the computer did not answer
// in its time: the read is the computer's timeout and starts the failure window, whichever of the waiter's and the
// fetch's equal timers fires first (#22409).
func withLauncherListBudget(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	cctx, cancel := context.WithTimeout(ctx, d)
	budget, _ := cctx.Deadline()
	if parent, ok := ctx.Deadline(); d >= launcherSyncTimeout && (!ok || parent.After(budget)) {
		cctx = context.WithValue(cctx, launcherListBudgetKey{}, budget)
	}
	return cctx, cancel
}

// launcherListBudgetRanOut: ctx ended on its withLauncherListBudget bound, a deadline no caller shortened.
func launcherListBudgetRanOut(ctx context.Context) bool {
	budget, ok := ctx.Value(launcherListBudgetKey{}).(time.Time)
	deadline, has := ctx.Deadline()
	return ok && has && deadline.Equal(budget) && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func launcherListFetchTimeout(ctx context.Context) time.Duration {
	timeout := launcherSyncTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > timeout {
			timeout = rem
		}
	}
	return timeout
}

// cachedLauncherList shares node reads by machine and host. Ordinary reads can serve a stale answer
// while a refresh runs or a recent failure delays retrying. Explicit refreshes and bypass reads ask the node directly.
func (s *Service) cachedLauncherList(ctx context.Context, machine string, opts launcherListReadOpts, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := &s.models.launcherLists
	cacheMachine := s.canonical(machine)
	if cacheMachine == "" {
		cacheMachine = machine
	}
	key := launcherListCacheKey{machine: cacheMachine, host: opts.host}
	connAt := s.deviceConnectedAt(cacheMachine)
	c.mu.Lock()

	if opts.refresh || opts.bypassRead {
		gen, allGen := c.gen[cacheMachine], c.allGen
		seq := c.allocSeqLocked(key)
		if opts.refresh {
			if c.refreshing == nil {
				c.refreshing = map[launcherListCacheKey]int{}
			}
			c.refreshing[key]++
		}
		c.mu.Unlock()
		if opts.refresh {
			defer func() {
				c.mu.Lock()
				c.refreshing[key]--
				if c.refreshing[key] <= 0 {
					delete(c.refreshing, key)
				}
				c.mu.Unlock()
			}()
		}
		raw, err := s.fetchLauncherListRaw(ctx, machine, opts.host, opts.refresh)
		if err != nil {
			return err
		}
		if json.Valid(raw) {
			c.mu.Lock()
			if c.gen[cacheMachine] == gen && c.allGen == allGen &&
				s.deviceConnectedAt(cacheMachine).Equal(connAt) &&
				(opts.refresh || c.refreshing[key] == 0) {
				c.storeLocked(key, raw, connAt, seq)
			}
			c.mu.Unlock()
		}
		return unmarshalLauncherList(raw, out)
	}

	raw, stale := c.getLocked(key, connAt)
	if raw != nil && !stale {
		c.mu.Unlock()
		return unmarshalLauncherList(raw, out)
	}
	if err := c.failureLocked(key, connAt); err != nil && !opts.retryFailed {
		c.mu.Unlock()
		if stale {
			return unmarshalLauncherList(raw, out)
		}
		return err
	}
	f := c.flights[key]
	if f != nil && !f.connAt.Equal(connAt) {
		delete(c.flights, key)
		f = nil
	}
	if stale && f != nil {
		c.mu.Unlock()
		return unmarshalLauncherList(raw, out)
	}
	if f == nil {
		c.nextFlight++
		f = &launcherListFlight{
			id:         c.nextFlight,
			gen:        c.gen[cacheMachine],
			allGen:     c.allGen,
			ver:        c.entryVer[key],
			connAt:     connAt,
			background: stale,
		}
		if c.flights == nil {
			c.flights = map[launcherListCacheKey]*launcherListFlight{}
		}
		c.flights[key] = f
	}
	if !stale {
		f.waiters++
	}
	sfKey := fmt.Sprintf("%s\x00%s\x00%d", key.machine, key.host, f.id)
	onEnter := c.onFlightEnter

	detachedBase := context.WithoutCancel(ctx)
	timeoutCtx := ctx
	if stale {
		timeoutCtx = detachedBase
	}
	timeout := launcherListFetchTimeout(timeoutCtx)
	ch := c.group.DoChan(sfKey, func() (any, error) {
		c.mu.Lock()
		if f.abandoned {
			if c.flights[key] == f {
				delete(c.flights, key)
			}
			c.mu.Unlock()
			return nil, context.Canceled
		}
		// Only recheck an entry from this connection. This flight may have lost its slot to a reconnect.
		entry, ok := c.entries[key]
		if ok && entry.connectedAt.Equal(f.connAt) && c.gen[cacheMachine] == f.gen && c.allGen == f.allGen {
			if raw, stale := c.getLocked(key, f.connAt); raw != nil && !stale {
				if c.flights[key] == f {
					delete(c.flights, key)
				}
				c.mu.Unlock()
				return raw, nil
			}
		}
		fetchCtx, cancel := context.WithTimeout(detachedBase, timeout)
		f.cancel = cancel
		seq := c.allocSeqLocked(key)
		c.mu.Unlock()
		defer cancel()

		raw, err := s.fetchLauncherListRaw(fetchCtx, machine, opts.host, false)
		c.mu.Lock()
		if c.flights[key] == f {
			delete(c.flights, key)
		}
		if !f.abandoned &&
			c.gen[cacheMachine] == f.gen && c.allGen == f.allGen && c.entryVer[key] == f.ver &&
			c.refreshing[key] == 0 &&
			s.deviceConnectedAt(cacheMachine).Equal(f.connAt) {
			if err == nil {
				c.storeLocked(key, raw, f.connAt, seq)
			} else if !errors.Is(err, context.Canceled) {
				c.storeFailureLocked(key, f.connAt, err)
			}
		}
		c.mu.Unlock()
		return raw, err
	})
	c.mu.Unlock()
	if onEnter != nil {
		onEnter(key)
	}
	if stale {
		return unmarshalLauncherList(raw, out)
	}

	select {
	case res := <-ch:
		c.mu.Lock()
		f.waiters--
		c.mu.Unlock()
		if res.Err != nil {
			if ctx.Err() != nil && errors.Is(res.Err, context.Canceled) {
				return ctx.Err()
			}
			return res.Err
		}
		raw, _ := res.Val.(json.RawMessage)
		return unmarshalLauncherList(raw, out)
	case <-ctx.Done():
		c.mu.Lock()
		f.waiters--
		if f.waiters == 0 && !f.background {
			f.abandoned = true
			if f.cancel != nil {
				f.cancel()
			}
			if c.flights[key] == f {
				delete(c.flights, key)
			}
			// The computer did not answer in its time: the same timeout the fetch's own timer would have recorded.
			if launcherListBudgetRanOut(ctx) &&
				c.gen[cacheMachine] == f.gen && c.allGen == f.allGen && c.entryVer[key] == f.ver &&
				c.refreshing[key] == 0 && s.deviceConnectedAt(cacheMachine).Equal(f.connAt) {
				c.storeFailureLocked(key, f.connAt, context.DeadlineExceeded)
			}
		}
		c.mu.Unlock()
		return ctx.Err()
	}
}
