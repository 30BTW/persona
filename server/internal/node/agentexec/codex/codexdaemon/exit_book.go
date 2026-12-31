package codexdaemon

import (
	"slices"
	"sync"
	"time"
)

const (
	// DefaultExitGrace is how long a Codex thread absent from live terminal panes
	// waits before being marked exited and eligible for background unsubscribe.
	DefaultExitGrace = 5 * time.Second
	// DefaultUnsubscribeTimeout bounds one background thread/unsubscribe RPC.
	DefaultUnsubscribeTimeout = 10 * time.Second
	// DefaultUnsubscribeRetry is the initial backoff after a failed or timed-out unsubscribe.
	DefaultUnsubscribeRetry = 15 * time.Second
	// DefaultUnsubscribeRetryMax caps exponential backoff for repeated unsubscribe failures.
	DefaultUnsubscribeRetryMax = 2 * time.Minute
)

// LiveThread is the server identity observed for a thread currently running in a live pane.
type LiveThread struct {
	serverID string
	home     string
}

// NewLiveThread constructs a LiveThread observation.
func NewLiveThread(serverID, home string) LiveThread {
	return LiveThread{serverID: serverID, home: home}
}

// ReleaseTarget describes the current daemon ownership state of an exited thread.
type ReleaseTarget struct {
	hasOwner    bool
	serverID    string
	generation  string
	idle        bool
	serverReady bool
	stillLoaded bool
}

// NewReleaseTarget builds a ReleaseTarget snapshot for PlanRelease.
// stillLoaded reports that the owning server's latest complete thread/loaded/list
// still includes the thread even if its initial thread/read failed or timed out.
func NewReleaseTarget(hasOwner bool, serverID, generation string, idle, serverReady, stillLoaded bool) ReleaseTarget {
	return ReleaseTarget{
		hasOwner:    hasOwner,
		serverID:    serverID,
		generation:  generation,
		idle:        idle,
		serverReady: serverReady,
		stillLoaded: stillLoaded,
	}
}

type exitEntry struct {
	live         bool
	missingSince time.Time
	exited       bool
	epoch        uint64
	serverID     string
	home         string
	releasedGen  string
	busy         bool
	activeToken  uint64
	transientSeq uint64
	startTrans   uint64
	fails        int
	nextRetry    time.Time
}

// ExitBook tracks pane-observed Codex daemon threads across pane exit grace,
// remembered-join forgetting, transient phone re-joins, reconnects during grace
// expiry, and bounded background unsubscribe retries until confirmed unloaded.
// Monotonic per-thread exit tombstones survive NoteUnloaded and Prune so a
// stale pre-exit join fence can never persist config.Joined afterwards.
type ExitBook struct {
	mu           sync.Mutex
	seq          uint64
	entries      map[string]*exitEntry
	tombstones   map[string]uint64 // monotonic per-thread exit/prune fence surviving entry deletion
	grace        time.Duration
	unsubTimeout time.Duration
	retryBase    time.Duration
	retryMax     time.Duration
	clock        func() time.Time
}

// NewExitBook creates an ExitBook with default grace, timeout and retry settings.
func NewExitBook() *ExitBook {
	return &ExitBook{
		entries:      map[string]*exitEntry{},
		tombstones:   map[string]uint64{},
		grace:        DefaultExitGrace,
		unsubTimeout: DefaultUnsubscribeTimeout,
		retryBase:    DefaultUnsubscribeRetry,
		retryMax:     DefaultUnsubscribeRetryMax,
		clock:        time.Now,
	}
}

// SetTiming overrides grace, unsubscribe timeout, and retry backoff durations (zero keeps default).
func (b *ExitBook) SetTiming(grace, unsubTimeout, retryBase, retryMax time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if grace > 0 {
		b.grace = grace
	}
	if unsubTimeout > 0 {
		b.unsubTimeout = unsubTimeout
	}
	if retryBase > 0 {
		b.retryBase = retryBase
	}
	if retryMax > 0 {
		b.retryMax = retryMax
	}
}

// SetClock replaces the clock used by Now; nil restores time.Now.
func (b *ExitBook) SetClock(fn func() time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if fn == nil {
		b.clock = time.Now
		return
	}
	b.clock = fn
}

// Now returns the book's current time.
func (b *ExitBook) Now() time.Time {
	b.mu.Lock()
	clock := b.clock
	b.mu.Unlock()
	if clock == nil {
		return time.Now()
	}
	return clock()
}

// UnsubscribeTimeout returns the bounded RPC timeout for background thread/unsubscribe.
func (b *ExitBook) UnsubscribeTimeout() time.Duration {
	b.mu.Lock()
	d := b.unsubTimeout
	b.mu.Unlock()
	if d <= 0 {
		return DefaultUnsubscribeTimeout
	}
	return d
}

func (b *ExitBook) bumpFenceLocked(id string) uint64 {
	b.seq++
	if b.tombstones == nil {
		b.tombstones = map[string]uint64{}
	}
	b.tombstones[id] = b.seq
	return b.seq
}

// Observe reconciles the set of Codex threads currently running in confirmed
// live panes at now, returning thread IDs that just crossed the exit grace
// period and must have any remembered join forgotten immediately.
func (b *ExitBook) Observe(live map[string]LiveThread, now time.Time, lookup func(id string) (serverID, home string)) []string {
	var missingNeedLookup []string
	b.mu.Lock()
	if b.entries == nil {
		b.entries = map[string]*exitEntry{}
	}
	for id, info := range live {
		if id == "" {
			continue
		}
		e := b.entries[id]
		if e == nil {
			e = &exitEntry{epoch: b.tombstones[id]}
			b.entries[id] = e
		}
		if e.exited {
			e.epoch = b.bumpFenceLocked(id)
		}
		e.live = true
		e.missingSince = time.Time{}
		e.exited = false
		e.releasedGen = ""
		e.fails = 0
		e.nextRetry = time.Time{}
		if info.serverID != "" {
			e.serverID = info.serverID
		}
		if info.home != "" {
			e.home = info.home
		}
	}
	for id, e := range b.entries {
		if _, ok := live[id]; ok {
			continue
		}
		if e.live {
			e.live = false
			e.missingSince = now
		}
		if (e.serverID == "" || e.home == "") && lookup != nil {
			missingNeedLookup = append(missingNeedLookup, id)
		}
	}
	b.mu.Unlock()

	type lookedUp struct {
		id, serverID, home string
	}
	var filled []lookedUp
	for _, id := range missingNeedLookup {
		sid, home := lookup(id)
		if sid != "" || home != "" {
			filled = append(filled, lookedUp{id: id, serverID: sid, home: home})
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	for _, f := range filled {
		if e := b.entries[f.id]; e != nil {
			if e.serverID == "" && f.serverID != "" {
				e.serverID = f.serverID
			}
			if e.home == "" && f.home != "" {
				e.home = f.home
			}
		}
	}
	grace := b.grace
	if grace <= 0 {
		grace = DefaultExitGrace
	}
	var newlyExited []string
	for id, e := range b.entries {
		if e.live || e.exited || e.missingSince.IsZero() {
			continue
		}
		if now.Sub(e.missingSince) >= grace {
			e.exited = true
			e.epoch = b.bumpFenceLocked(id)
			newlyExited = append(newlyExited, id)
		}
	}
	slices.Sort(newlyExited)
	return newlyExited
}

// IsExited reports whether id is currently marked exited (not running in a live pane).
func (b *ExitBook) IsExited(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	return e != nil && e.exited && !e.live
}

// Epoch returns id's current monotonic exit/prune fence generation.
func (b *ExitBook) Epoch(id string) uint64 {
	if b == nil || id == "" {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tombstones[id]
}

// JoinFence captures whether id is currently exited and its monotonic fence
// generation BEFORE acquiring a join queue slot. Because tombstones survive
// NoteUnloaded and Prune, CanRememberJoin rejects stale pre-exit fences even
// after the entry has been unloaded or pruned.
func (b *ExitBook) JoinFence(id string) (exited bool, fence uint64) {
	if b == nil || id == "" {
		return false, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	return e != nil && e.exited && !e.live, b.tombstones[id]
}

// CanRememberJoin reports whether a join started with fence may still persist
// config.Joined for id.
func (b *ExitBook) CanRememberJoin(id string, fence uint64) bool {
	if b == nil || id == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	if e != nil && e.exited && !e.live {
		return false
	}
	return b.tombstones[id] == fence
}

// Tracked reports whether id is currently present in the exit book.
func (b *ExitBook) Tracked(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.entries[id]
	return ok
}

// PlanRelease inspects all exited threads (calling inspect outside the lock)
// and returns the sorted IDs currently due for background thread/unsubscribe.
// Threads whose app-server is not ready or whose authoritative loaded list
// still names the thread are retained rather than dropped.
func (b *ExitBook) PlanRelease(now time.Time, inspect func(id, serverID, home string) ReleaseTarget) []string {
	type probe struct {
		id, serverID, home string
		epoch              uint64
	}
	b.mu.Lock()
	var probes []probe
	for id, e := range b.entries {
		if e.exited && !e.live {
			probes = append(probes, probe{id: id, serverID: e.serverID, home: e.home, epoch: e.epoch})
		}
	}
	b.mu.Unlock()
	if len(probes) == 0 {
		return nil
	}
	results := make([]ReleaseTarget, len(probes))
	for i, p := range probes {
		results[i] = inspect(p.id, p.serverID, p.home)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var due []string
	for i, p := range probes {
		e := b.entries[p.id]
		if e == nil || !e.exited || e.live || e.epoch != p.epoch {
			continue
		}
		t := results[i]
		if t.hasOwner {
			if t.serverID != "" {
				e.serverID = t.serverID
			}
			if !t.idle {
				// Active turn or pending post-exit phone plan/ask: release again once idle.
				e.releasedGen = ""
				continue
			}
			if !e.busy && e.releasedGen != t.generation && (e.nextRetry.IsZero() || !now.Before(e.nextRetry)) {
				due = append(due, p.id)
			}
			continue
		}
		if t.stillLoaded || !t.serverReady {
			if !t.serverReady {
				e.releasedGen = ""
			}
			continue
		}
		// Confirmed unloaded on a ready server.
		if !e.busy {
			b.bumpFenceLocked(p.id)
			delete(b.entries, p.id)
		}
	}
	slices.Sort(due)
	return due
}

// StartRelease claims id for one background unsubscribe attempt on currentGen
// and returns a per-attempt token for EndRelease. Both periodic scans and event
// triggers pass currentGen so duplicate idle events never re-run unsubscribe.
func (b *ExitBook) StartRelease(id, currentGen string, now time.Time) (uint64, bool) {
	if b == nil || id == "" {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	if e == nil || !e.exited || e.live || e.busy {
		return 0, false
	}
	if currentGen != "" && e.releasedGen == currentGen {
		return 0, false
	}
	if !e.nextRetry.IsZero() && now.Before(e.nextRetry) {
		return 0, false
	}
	b.seq++
	e.busy = true
	e.activeToken = b.seq
	e.startTrans = e.transientSeq
	return e.activeToken, true
}

// EndRelease records the outcome of the release attempt identified by token.
// If NoteTransientJoin ran concurrently (advancing transientSeq), EndRelease
// releases busy without marking generation released so the thread still
// releases again once the transient phone turn becomes idle.
func (b *ExitBook) EndRelease(id, generation string, token uint64, err error, now time.Time) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	if e == nil || (token != 0 && e.activeToken != token) {
		return
	}
	e.busy = false
	e.activeToken = 0
	if !e.exited || e.live || e.transientSeq != e.startTrans {
		return
	}
	if err == nil {
		e.releasedGen = generation
		e.fails = 0
		e.nextRetry = time.Time{}
		return
	}
	e.fails++
	base, maxWait := b.retryBase, b.retryMax
	if base <= 0 {
		base = DefaultUnsubscribeRetry
	}
	if maxWait <= 0 {
		maxWait = DefaultUnsubscribeRetryMax
	}
	e.nextRetry = now.Add(Backoff(e.fails, base, maxWait, DefaultJitter))
}

// NoteTransientJoin clears prior release completion and invalidates any
// in-flight release completion token for an exited thread when a client
// transiently joins it, so it releases again once idle.
func (b *ExitBook) NoteTransientJoin(id string) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil && e.exited && !e.live {
		e.releasedGen = ""
		e.fails = 0
		e.nextRetry = time.Time{}
		e.transientSeq++
	}
}

// NoteUnloaded removes an exited thread once a ready app-server refresh confirms
// the thread is no longer loaded.
func (b *ExitBook) NoteUnloaded(id string) {
	b.noteUnloaded(id, "", 0, false)
}

// NoteUnloadedFenced removes an exited thread only if its owning serverID and
// exit epoch still match the refresh snapshot that confirmed absence.
// expectedEpoch is compared strictly (0 does not act as a wildcard).
func (b *ExitBook) NoteUnloadedFenced(id, serverID string, expectedEpoch uint64) {
	b.noteUnloaded(id, serverID, expectedEpoch, true)
}

func (b *ExitBook) noteUnloaded(id, serverID string, expectedEpoch uint64, checkEpoch bool) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	if e == nil || !e.exited || e.live || e.busy {
		return
	}
	if serverID != "" && e.serverID != "" && e.serverID != serverID {
		return
	}
	if checkEpoch && e.epoch != expectedEpoch {
		return
	}
	b.bumpFenceLocked(id)
	delete(b.entries, id)
}

// Prune removes entries belonging to explicitly removed Codex homes or server
// IDs while preserving tombstones and entries for other homes.
func (b *ExitBook) Prune(shouldRemoveHome func(string) bool, serverIDs map[string]bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, e := range b.entries {
		if (e.home != "" && shouldRemoveHome != nil && shouldRemoveHome(e.home)) ||
			(e.serverID != "" && serverIDs[e.serverID]) {
			b.bumpFenceLocked(id)
			delete(b.entries, id)
		}
	}
}

// EvaluateServerReadiness checks whether the app-server(s) relevant to
// (serverID, home) are currently ready. When serverID is known, readiness
// requires that exact server to be ready; otherwise at least one matching
// server must exist in serverHomes and every matching server must be ready.
func EvaluateServerReadiness(serverID, home string, readyByID map[string]bool, serverHomes map[string]string) bool {
	if serverID != "" {
		return readyByID[serverID]
	}
	matched := 0
	for id, h := range serverHomes {
		if home == "" || h == home {
			matched++
			if !readyByID[id] {
				return false
			}
		}
	}
	return matched > 0
}
