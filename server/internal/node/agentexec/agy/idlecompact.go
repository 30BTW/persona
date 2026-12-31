package agy

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// defaultIdleMaxConcurrent bounds how many automatic idle compactions can run
	// concurrently across a node so a cold start or periodic sweep does not spawn
	// an unbounded storm of Antigravity ACP workers at once.
	defaultIdleMaxConcurrent = 2

	agyIdleAgentName = "agy"
)

// IdleRuntime reports whether a runtime connection whose hello names agent is one idle compaction looks after.
func IdleRuntime(agent string) bool { return agent == agyIdleAgentName }

// IdleThresholds holds the effective thresholds for one Antigravity session.
type IdleThresholds struct {
	thresholds       assistantwire.AgyIdleThresholds
	assistant        bool
	explicit         bool
	skipIdleBackstop bool
	warmTokens       int
}

// IdleLimits computes the thresholds policy p holds session id to. assistant says it is an Assistant conversation.
func IdleLimits(p assistantwire.AgyIdleCompaction, id string, assistant bool) IdleThresholds {
	mainOrLead := slices.Contains(p.MainCompactSessions, id)
	assistant = assistant || mainOrLead
	limits := IdleThresholds{
		thresholds:       p.For(assistant),
		assistant:        assistant,
		skipIdleBackstop: p.AssistantMainLeadsOnly && assistant && !mainOrLead,
	}
	// Every Assistant conversation compacts between turns at the window (#24940); task Agents keep their thresholds.
	if assistant && p.MainCompactWindow > 0 {
		limits.warmTokens = p.MainCompactWindow
	}
	return limits
}

// ExplicitIdleLimits are the thresholds of an input that asked for the compaction of row's session itself. They replace
// the automatic time and size thresholds only.
func ExplicitIdleLimits(row proto.Session) IdleThresholds {
	limits := IdleThresholds{explicit: true}
	limits.thresholds.Enabled, limits.thresholds.ContextTokens = true, int(row.ContextTokens)
	return limits
}

// Assistant reports whether the session is held to an Assistant conversation's thresholds.
func (l IdleThresholds) Assistant() bool { return l.assistant }

// Explicit reports whether an input asked for the compaction itself.
func (l IdleThresholds) Explicit() bool { return l.explicit }

// IdleLook is one look at a row against its thresholds. The zero look is not due.
type IdleLook struct {
	row       proto.Session
	limits    IdleThresholds
	now       time.Time
	proactive bool
	warm      bool
	due       bool
}

// Look holds row against l before anything is read from disk. A proactive look runs at a turn's end or on the reaper's
// sweep; one before an input is due by the soft window only near hardLimit, the model's window.
func (l IdleThresholds) Look(row proto.Session, hardLimit int, now time.Time, proactive bool) IdleLook {
	tokens := int(row.ContextTokens)
	age := now.Sub(row.UpdatedAt)
	look := IdleLook{row: row, limits: l, now: now, proactive: proactive}
	look.warm = l.assistant && WarmDue(l.warmTokens, tokens, hardLimit, row.UpdatedAt, now, proactive)
	switch {
	case !l.thresholds.Enabled || (!look.warm && tokens < l.thresholds.ContextTokens):
	case l.skipIdleBackstop && proactive && !look.warm:
		// Main/leads-only: proactive long-idle backstop skips one-off Assistant chats; warm and pre-input stay.
	case proactive && !look.warm && (row.UpdatedAt.IsZero() || age > maxIdleAge(l.thresholds.IdleMinutes)):
		// Skip dormant sessions (or rows with unknown last activity) before the owner reads the disk for its
		// guards on every periodic sweep. Pre-input compaction (proactive == false) still runs when the session
		// is explicitly woken by a new message.
	default:
		look.due = true
	}
	return look
}

// Due reports whether the row's size and age allow a compaction; its guards and its ledger are still to be asked.
func (k IdleLook) Due() bool { return k.due }

// IdleMatch describes an eligible automatic or explicit compaction trigger.
type IdleMatch struct {
	explicit  bool
	idleFor   time.Duration
	threshold int
	warm      bool
	rowAt     time.Time
}

// IdleFor returns how long the session has been observed safe-idle.
func (m IdleMatch) IdleFor() time.Duration { return m.idleFor }

// Threshold returns the matched token threshold, or 0 when compaction may not start.
func (m IdleMatch) Threshold() int { return m.threshold }

// Warm reports whether this match was triggered by the soft warm window.
func (m IdleMatch) Warm() bool { return m.warm }

// IdleAttempt identifies one in-flight compaction attempt for stale-owner
// rollback and attemptToken fencing.
type IdleAttempt struct {
	token             uint64
	probe             bool
	rowAt             time.Time
	previousAttempted bool
	previousAt        time.Time
	previousWarm      bool
}

// Token returns the monotonic attempt token assigned by IdleCompactor.
func (a IdleAttempt) Token() uint64 { return a.token }

// IdleSessionSnapshot is a read-only value copy of one session's tracked idle
// compaction state.
type IdleSessionSnapshot[H comparable] struct{ st idleSession[H] }

// Host returns the last owning connection recorded for the session.
func (s IdleSessionSnapshot[H]) Host() H { return s.st.host }

// AttemptToken returns the active attempt token, or 0 when idle.
func (s IdleSessionSnapshot[H]) AttemptToken() uint64 { return s.st.attemptToken }

// WarmAttempt reports whether the recorded attempt was a warm compaction.
func (s IdleSessionSnapshot[H]) WarmAttempt() bool { return s.st.warmAttempt }

// SafeIdleSince returns when the session was first observed safe-idle.
func (s IdleSessionSnapshot[H]) SafeIdleSince() time.Time { return s.st.safeIdleSince }

// LastRowTime returns the last observed session UpdatedAt timestamp.
func (s IdleSessionSnapshot[H]) LastRowTime() time.Time { return s.st.lastRowTime }

// Attempted reports whether compaction is currently latched for the session.
func (s IdleSessionSnapshot[H]) Attempted() bool { return s.st.attempted }

// CompactedRowAt returns the row timestamp watermark of the last successful compaction.
func (s IdleSessionSnapshot[H]) CompactedRowAt() time.Time { return s.st.compactedRowAt }

// LastAttempt returns when the last compaction attempt started or failed.
func (s IdleSessionSnapshot[H]) LastAttempt() time.Time { return s.st.lastAttempt }

// Failures returns the consecutive transient failure count.
func (s IdleSessionSnapshot[H]) Failures() int { return s.st.failures }

// Uncompactable reports whether the session is latched as permanently unreadable.
func (s IdleSessionSnapshot[H]) Uncompactable() bool { return s.st.uncompactable }

type idleSession[H comparable] struct {
	host               H
	gen                uint64
	attemptToken       uint64
	warmAttempt        bool
	explicit           bool
	safeIdleSince      time.Time
	warmIdleSince      time.Time
	lastRowTime        time.Time
	lastTokens         int
	attempted          bool
	compactedRowAt     time.Time
	lastAttempt        time.Time
	failures           int // failed attempts in a row, for RetryDelay
	uncompactable      bool
	uncompactableRowAt time.Time
}

// IdleCandidate is one tracked session Reconcile or Unlisted found out of step with the connections. The owner of the
// connections decides about it off the ledger's lock; Adopt and Drop then act only on state unchanged since.
type IdleCandidate[H comparable] struct {
	id    string
	host  H
	state *idleSession[H]
	gen   uint64
}

// ID is the session's id.
func (c IdleCandidate[H]) ID() string { return c.id }

// Host is the connection that may take the session over, or the last one recorded for a session no list names.
func (c IdleCandidate[H]) Host() H { return c.host }

// IdleCompactor is the ledger of Antigravity's automatic and pre-input compactions: the per-session state table, the
// concurrency slots, the attempt tokens and the clock, under one lock of its own. It takes the facts of a session as
// values and answers with decisions and the persisted-marker change to save. It calls nothing back and reads no
// connection: H only names the connection a session was last seen on. Its zero value is ready for use.
type IdleCompactor[H comparable] struct {
	mu            sync.Mutex
	nowFn         func() time.Time
	maxConcurrent int // <= 0 uses defaultIdleMaxConcurrent
	inFlight      int
	attemptSeq    uint64
	sessions      map[string]*idleSession[H]
}

// IdleQuotaScope builds the quota scope for a runtime-backed launcher.
func IdleQuotaScope(rowLauncher, helloLauncher, hostID, agent string, scopeOf func(runtime, launcher string) string) string {
	launcher := cmp.Or(rowLauncher, helloLauncher, agent)
	return proto.AgyAccountScope(launcher, scopeOf(hostID, launcher))
}

// SetClock overrides the clock used for idle-compaction timestamps and
// cooldowns. A nil function restores time.Now.
func (c *IdleCompactor[H]) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.nowFn = now
	c.mu.Unlock()
}

// Now returns the current time from the configured clock or time.Now.
func (c *IdleCompactor[H]) Now() time.Time {
	c.mu.Lock()
	clock := c.nowFn
	c.mu.Unlock()
	if clock != nil {
		return clock()
	}
	return time.Now()
}

// SetMaxConcurrent overrides the maximum number of concurrent automatic idle
// compactions for this compactor. Non-positive values restore
// defaultIdleMaxConcurrent.
func (c *IdleCompactor[H]) SetMaxConcurrent(limit int) {
	c.mu.Lock()
	c.maxConcurrent = limit
	c.mu.Unlock()
}

// MaxConcurrent returns the effective concurrency cap for automatic idle
// compactions.
func (c *IdleCompactor[H]) MaxConcurrent() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxConcurrentLocked()
}

func (c *IdleCompactor[H]) maxConcurrentLocked() int {
	if c.maxConcurrent > 0 {
		return c.maxConcurrent
	}
	return defaultIdleMaxConcurrent
}

// InFlight returns the number of concurrency slots currently held.
func (c *IdleCompactor[H]) InFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inFlight
}

// TryAcquireSlot reserves one automatic compaction concurrency slot if under
// the compactor's configured cap.
func (c *IdleCompactor[H]) TryAcquireSlot() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight >= c.maxConcurrentLocked() {
		return false
	}
	c.inFlight++
	return true
}

// ReleaseSlot releases one previously acquired compaction concurrency slot.
func (c *IdleCompactor[H]) ReleaseSlot() {
	c.mu.Lock()
	if c.inFlight > 0 {
		c.inFlight--
	}
	c.mu.Unlock()
}

// Snapshot returns a read-only copy of the tracked idle-compaction state for
// id, if present.
func (c *IdleCompactor[H]) Snapshot(id string) (IdleSessionSnapshot[H], bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[id]
	if st == nil {
		return IdleSessionSnapshot[H]{}, false
	}
	return IdleSessionSnapshot[H]{st: *st}, true
}

// apply takes one observation of row into st. settled reports that it began a safe-idle period on a session already
// known: the end of a turn, or of whatever kept the session busy, that this node saw happen. The other results are the
// persisted markers the observation made stale.
func (st *idleSession[H]) apply(known bool, saved record.AgyIdleMarkers, row proto.Session, safe bool, limits IdleThresholds, now time.Time) (settled, clearPersisted, clearCompacted bool) {
	if saved.Unreadable() && !st.uncompactable {
		st.uncompactable = true
		st.uncompactableRowAt = saved.UnreadableAt()
	}
	if saved.Compacted() && !st.attempted && st.lastAttempt.IsZero() {
		st.attempted = true
		st.compactedRowAt = saved.CompactedAt()
	}
	tokenThreshold := limits.thresholds.ContextTokens
	if limits.warmTokens > 0 {
		if st.warmAttempt {
			tokenThreshold = limits.warmTokens
		} else if (saved.Unreadable() || saved.Compacted()) && st.lastAttempt.IsZero() {
			// A session restored after a restart could have been compacted under either trigger.
			tokenThreshold = min(tokenThreshold, limits.warmTokens)
		}
	}
	if st.explicit && (st.attemptToken != 0 || preInputDue(int(row.ContextTokens), int(row.ContextWindow))) {
		// A small model can be full below the automatic idle threshold.
		tokenThreshold = 0
	}
	if int(row.ContextTokens) < tokenThreshold {
		st.attempted = false
		st.compactedRowAt = time.Time{}
		st.lastAttempt = time.Time{}
		st.attemptToken = 0
		st.warmAttempt = false
		st.failures = 0
		if st.uncompactable || saved.Unreadable() {
			st.uncompactable = false
			st.uncompactableRowAt = time.Time{}
			clearPersisted = true
		}
		if saved.Compacted() {
			clearCompacted = true
		}
	} else if st.uncompactable && !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.uncompactableRowAt) {
		st.uncompactable = false
		st.uncompactableRowAt = time.Time{}
		st.attempted = false
		st.compactedRowAt = time.Time{}
		st.lastAttempt = time.Time{}
		st.failures = 0
		st.warmAttempt = false
		clearPersisted = true
		if saved.Compacted() {
			clearCompacted = true
		}
	} else if st.attempted && !st.compactedRowAt.IsZero() && st.attemptToken == 0 &&
		(row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || (!row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.compactedRowAt.Add(5*time.Second)))) {
		// Real activity (a new working/blocked turn or a timestamp past post-compact settlement) clears the compaction watermark.
		st.attempted = false
		st.compactedRowAt = time.Time{}
		st.lastAttempt = time.Time{}
		st.failures = 0
		st.warmAttempt = false
		clearCompacted = true
	} else if !st.attempted && st.failures > 0 && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.lastAttempt) {
		st.lastAttempt = time.Time{}
		st.failures = 0
		st.warmAttempt = false
	}
	if !safe {
		st.safeIdleSince = time.Time{}
		st.warmIdleSince = time.Time{}
		st.lastRowTime = row.UpdatedAt
		st.lastTokens = int(row.ContextTokens)
		st.gen++
		return false, clearPersisted, clearCompacted
	}
	// Note when we actually observe safe idle begin. The row timestamp alone may predate a guard clearing (for
	// example a pending interaction), and newer activity begins it again.
	if st.warmIdleSince.IsZero() || st.warmIdleSince.After(now) || row.UpdatedAt.After(st.lastRowTime) {
		st.warmIdleSince = now
		settled = known
	}
	if st.safeIdleSince.IsZero() {
		if !row.UpdatedAt.IsZero() && !row.UpdatedAt.After(now) {
			st.safeIdleSince = row.UpdatedAt
		} else {
			st.safeIdleSince = now
		}
	} else if st.safeIdleSince.After(now) {
		// On a wall-clock rollback, reset safeIdleSince to now rather than an older row.UpdatedAt so
		// rollback cannot immediately trip IdleMinutes and trigger a false compaction.
		st.safeIdleSince = now
	} else if !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.safeIdleSince) {
		if row.UpdatedAt.After(now) {
			st.safeIdleSince = now
		} else {
			st.safeIdleSince = row.UpdatedAt
		}
	}
	st.lastRowTime = row.UpdatedAt
	st.lastTokens = int(row.ContextTokens)
	st.gen++
	return settled, clearPersisted, clearCompacted
}

// Warming reports whether a warm compaction, one started at a turn's end, is in flight for session id.
func (c *IdleCompactor[H]) Warming(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[id]
	return st != nil && st.attemptToken != 0 && st.warmAttempt
}

func (c *IdleCompactor[H]) sessionLocked(id string) (st *idleSession[H], known bool) {
	if st = c.sessions[id]; st != nil {
		return st, true
	}
	if c.sessions == nil {
		c.sessions = map[string]*idleSession[H]{}
	}
	st = &idleSession[H]{}
	c.sessions[id] = st
	return st, false
}

func (c *IdleCompactor[H]) observeLocked(h H, row proto.Session, safe bool, limits IdleThresholds, saved record.AgyIdleMarkers, now time.Time) (st *idleSession[H], settled bool, save record.AgyIdleObservation) {
	st, known := c.sessionLocked(row.SessionID)
	var none H
	if h != none {
		st.host = h
	}
	settled, clearPersisted, clearCompacted := st.apply(known, saved, row, safe, limits, now)
	return st, settled, record.ClearAgyIdleMarkers(clearPersisted, clearCompacted)
}

// Observe records one listed row of a session on connection h. safe says that nothing keeps the session from an
// automatic compaction, saved are its persisted markers. turnEnded reports a turn that ended at or above the soft
// window: the session compacts now, not before the next input (#35565). save is the marker change to persist.
func (c *IdleCompactor[H]) Observe(h H, row proto.Session, safe bool, limits IdleThresholds, saved record.AgyIdleMarkers, now time.Time) (turnEnded bool, save record.AgyIdleObservation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, settled, save := c.observeLocked(h, row, safe, limits, saved, now)
	return settled && limits.thresholds.Enabled && limits.assistant &&
		WarmDue(limits.warmTokens, int(row.ContextTokens), 0, row.UpdatedAt, now, true), save
}

// Match records a due look as Observe does and answers whether a compaction may start; the match has a zero threshold
// when none may. retry says the account's last failure was this session's, which keeps its idle qualification.
func (c *IdleCompactor[H]) Match(h H, look IdleLook, safe, retry bool, saved record.AgyIdleMarkers) (match IdleMatch, save record.AgyIdleObservation) {
	if !look.due {
		return IdleMatch{}, save
	}
	row, limits, now := look.row, look.limits, look.now
	c.mu.Lock()
	defer c.mu.Unlock()
	st, _, save := c.observeLocked(h, row, safe, limits, saved, now)
	if !safe || st.safeIdleSince.IsZero() {
		return IdleMatch{}, save
	}
	idleFor, age := now.Sub(st.safeIdleSince), now.Sub(row.UpdatedAt)
	idle := IdleMatch{explicit: limits.explicit, idleFor: idleFor, rowAt: row.UpdatedAt}
	maxAge := maxIdleAge(limits.thresholds.IdleMinutes)
	minIdle := time.Duration(limits.thresholds.IdleMinutes) * time.Minute
	idleEligible := int(row.ContextTokens) >= limits.thresholds.ContextTokens && (idleFor >= minIdle || retry)
	if idleEligible && look.proactive && (row.UpdatedAt.IsZero() || age < 0 || age > maxAge || idleFor > maxAge) {
		idleEligible = false
	}
	cooling := !st.lastAttempt.IsZero() && now.Sub(st.lastAttempt) < RetryDelay(st.failures)
	if st.attempted || st.uncompactable || cooling || (!idleEligible && !look.warm) {
		return idle, save
	}
	match = idle
	if idleEligible {
		match.threshold = limits.thresholds.ContextTokens
	} else {
		match.threshold, match.warm = limits.warmTokens, true
	}
	return match, save
}

// Begin latches the session for the compaction match allowed on connection h and returns the attempt Settle ends.
// probe says the account admitted it as a recovery probe.
func (c *IdleCompactor[H]) Begin(h H, id string, match IdleMatch, probe bool, now time.Time) IdleAttempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, _ := c.sessionLocked(id)
	c.attemptSeq++
	attempt := IdleAttempt{
		token:             c.attemptSeq,
		probe:             probe,
		rowAt:             match.rowAt,
		previousAttempted: st.attempted,
		previousAt:        st.lastAttempt,
		previousWarm:      st.warmAttempt,
	}
	st.attemptToken = attempt.token
	st.warmAttempt = match.warm
	st.explicit = match.explicit
	st.attempted = true
	st.lastAttempt = now
	st.gen++
	var none H
	if h != none {
		st.host = h
	}
	return attempt
}

// Settle ends attempt with the compaction's result, nil for a success, and returns the marker change to persist. A
// result from a connection that lost the session meanwhile (stale) rolls the attempt back, and one of an attempt no
// longer current changes nothing. A success latches the row time it reached, at least rowAt, the session's row now. A
// permanent unreadable failure latches until activity; quota and probe failures leave the wait to the account's
// cooldown; any other advances the session's own backoff.
func (c *IdleCompactor[H]) Settle(id string, attempt IdleAttempt, stale bool, rowAt time.Time, err error, now time.Time) (save record.AgyIdleObservation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[id]
	if st == nil || attempt.token == 0 || st.attemptToken != attempt.token {
		return save
	}
	st.attemptToken = 0
	st.gen++
	switch {
	case stale:
		st.attempted = attempt.previousAttempted
		st.lastAttempt = attempt.previousAt
		st.warmAttempt = attempt.previousWarm
	case err == nil:
		st.compactedRowAt = slices.MaxFunc([]time.Time{attempt.rowAt, rowAt, st.lastRowTime}, time.Time.Compare)
		return record.MarkAgyIdleCompacted(st.compactedRowAt)
	case UnreadableError(err) && !st.lastRowTime.After(attempt.rowAt):
		st.attempted = false
		st.lastAttempt = now
		st.failures = 0
		st.uncompactable = true
		st.uncompactableRowAt = attempt.rowAt
		return record.MarkAgyIdleUnreadable(attempt.rowAt)
	case QuotaFailure(err) || attempt.probe:
		// The account cooldown owns this retry. The ordinary session delay
		// could otherwise grow past the two-hour quota ceiling.
		st.attempted = false
		st.lastAttempt = time.Time{}
		st.failures = 0
	default:
		st.attempted = false
		st.lastAttempt = now
		st.failures++
	}
	return save
}

// Unlisted are the sessions tracked on h, or on no connection, that h's list no longer names.
func (c *IdleCompactor[H]) Unlisted(h H, listed map[string]bool) (gone []IdleCandidate[H]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var none H
	for id, st := range c.sessions {
		if !listed[id] && (st.host == none || st.host == h) {
			gone = append(gone, IdleCandidate[H]{id: id, host: st.host, state: st, gen: st.gen})
		}
	}
	return gone
}

// Reconcile compares the ledger with the sessions the connections list now: moved ones are listed by another connection
// than the one recorded, gone ones by none.
func (c *IdleCompactor[H]) Reconcile(live map[string]H) (moved, gone []IdleCandidate[H]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var none H
	for id, st := range c.sessions {
		h, listed := live[id]
		switch {
		case !listed:
			gone = append(gone, IdleCandidate[H]{id: id, host: st.host, state: st, gen: st.gen})
		case h != none && h != st.host:
			moved = append(moved, IdleCandidate[H]{id: id, host: h, state: st, gen: st.gen})
		}
	}
	return moved, gone
}

// Adopt records the connection that took each session over.
func (c *IdleCompactor[H]) Adopt(moved []IdleCandidate[H]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range moved {
		if m.currentLocked(c) {
			m.state.host = m.host
			m.state.gen++
		}
	}
}

// Drop forgets the sessions nothing owns any more.
func (c *IdleCompactor[H]) Drop(gone []IdleCandidate[H]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range gone {
		if g.currentLocked(c) {
			delete(c.sessions, g.id)
		}
	}
}

// currentLocked: pointer identity and the generation keep a decision made off the lock from clobbering a concurrent
// change or a state made anew under the same id.
func (c IdleCandidate[H]) currentLocked(book *IdleCompactor[H]) bool {
	return c.state != nil && book.sessions[c.id] == c.state && c.state.gen == c.gen
}

// RowExplicitCompact reports whether row offers a compaction right before an input: a loaded session of a local worker,
// not a terminal or an Assistant conversation, with none running.
func RowExplicitCompact(row proto.Session) bool {
	return row.Capabilities != nil && row.Capabilities.IdleCompactIfFull && row.Capabilities.Send &&
		row.PaneID == "" && !row.Assistant && !row.Compaction.Running()
}

// AwaitIdleInput waits for a compaction an input started: to its end, or to checkpoint, which admits the input early
// (nil: only the end does). It returns finish's error when it saw the end; else finish runs once the prompt is done,
// even after the caller has left.
func AwaitIdleInput(ctx context.Context, done, checkpoint <-chan struct{}, finish func() error) error {
	select {
	case <-done:
		return finish()
	case <-checkpoint:
	case <-ctx.Done():
	}
	go func() {
		<-done
		_ = finish()
	}()
	return ctx.Err()
}
