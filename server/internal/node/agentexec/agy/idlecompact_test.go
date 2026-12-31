package agy

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// idleDesk is a ledger with what its caller knows of the sessions: the policy, which are Assistant conversations, which
// something keeps from compacting, and the markers it persisted. Connections go by their names.
type idleDesk struct {
	IdleCompactor[string]
	policy     assistantwire.AgyIdleCompaction
	assistants map[string]bool
	guarded    map[string]bool
	saved      map[string]record.AgyIdleMarkers
}

func newIdleDesk() *idleDesk {
	return &idleDesk{
		policy: assistantwire.AgyIdleCompaction{
			Enabled:                true,
			IdleMinutes:            10,
			ContextTokens:          200_000,
			AssistantIdleMinutes:   10,
			AssistantContextTokens: 200_000,
		},
		assistants: map[string]bool{},
		guarded:    map[string]bool{},
		saved:      map[string]record.AgyIdleMarkers{},
	}
}

func (d *idleDesk) limits(id string) IdleThresholds {
	return IdleLimits(d.policy.Normalize(), id, d.assistants[id])
}

func (d *idleDesk) save(id string, sample record.AgyIdleObservation) {
	d.saved[id], _ = d.saved[id].Observe(sample)
}

func (d *idleDesk) safe(row proto.Session) bool { return RowSafeIdle(row) && !d.guarded[row.SessionID] }

// observe records row as a list from h does and reports a turn that ended at the soft window.
func (d *idleDesk) observe(h string, row proto.Session, now time.Time) bool {
	ended, sample := d.Observe(h, row, d.safe(row), d.limits(row.SessionID), d.saved[row.SessionID], now)
	d.save(row.SessionID, sample)
	return ended
}

func (d *idleDesk) ready(h string, row proto.Session, now time.Time, proactive bool) IdleMatch {
	look := d.limits(row.SessionID).Look(row, int(row.ContextWindow), now, proactive)
	match, sample := d.Match(h, look, d.safe(row), false, d.saved[row.SessionID])
	d.save(row.SessionID, sample)
	return match
}

func (d *idleDesk) begin(h, id string, now time.Time, warm bool) IdleAttempt {
	return d.Begin(h, id, IdleMatch{warm: warm}, false, now)
}

func (d *idleDesk) settle(id string, attempt IdleAttempt, stale bool, rowAt time.Time, err error, now time.Time) {
	d.save(id, d.Settle(id, attempt, stale, rowAt, err, now))
}

// compact runs a whole attempt that ends with err when row is ready, and reports whether there was one.
func (d *idleDesk) compact(h string, row proto.Session, now time.Time, proactive bool, err error) bool {
	match := d.ready(h, row, now, proactive)
	if match.Threshold() == 0 {
		return false
	}
	d.settle(row.SessionID, d.Begin(h, row.SessionID, match, false, now), false, row.UpdatedAt, err, now)
	return true
}

var (
	errIdleTransient  = &rpc.Error{Code: "failed", Message: "Antigravity conversation operation timed out"}
	errIdleUnreadable = &rpc.Error{Code: "failed", Message: "Failed to read session"}
	errIdleQuota      = &rpc.Error{Code: "resource_exhausted", Message: "quota"}
)

func TestIdleCompactorSlotCapAndConcurrency(t *testing.T) {
	var c IdleCompactor[string]
	if got := c.MaxConcurrent(); got != defaultIdleMaxConcurrent {
		t.Fatalf("default MaxConcurrent = %d, want %d", got, defaultIdleMaxConcurrent)
	}
	for i := range defaultIdleMaxConcurrent {
		if !c.TryAcquireSlot() {
			t.Fatalf("slot %d rejected below cap", i)
		}
	}
	if c.TryAcquireSlot() {
		t.Fatal("TryAcquireSlot exceeded default concurrency cap")
	}
	if got := c.InFlight(); got != defaultIdleMaxConcurrent {
		t.Fatalf("InFlight = %d, want %d", got, defaultIdleMaxConcurrent)
	}

	c.ReleaseSlot()
	if got := c.InFlight(); got != defaultIdleMaxConcurrent-1 {
		t.Fatalf("InFlight after release = %d, want %d", got, defaultIdleMaxConcurrent-1)
	}
	c.ReleaseSlot()
	c.ReleaseSlot() // extra release must clamp at 0
	if got := c.InFlight(); got != 0 {
		t.Fatalf("InFlight after extra release = %d, want 0", got)
	}

	c.SetMaxConcurrent(3)
	if got := c.MaxConcurrent(); got != 3 {
		t.Fatalf("MaxConcurrent(3) = %d, want 3", got)
	}
	c.SetMaxConcurrent(0)
	if got := c.MaxConcurrent(); got != defaultIdleMaxConcurrent {
		t.Fatalf("MaxConcurrent(0) = %d, want default %d", got, defaultIdleMaxConcurrent)
	}

	// Concurrent slot stress: in-flight count must never exceed the cap.
	c.SetMaxConcurrent(2)
	var peak atomic.Int32
	var cur atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				if c.TryAcquireSlot() {
					n := cur.Add(1)
					for {
						old := peak.Load()
						if n <= old || peak.CompareAndSwap(old, n) {
							break
						}
					}
					cur.Add(-1)
					c.ReleaseSlot()
				}
			}
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > 2 {
		t.Fatalf("concurrent peak slots = %d, want <= 2", p)
	}
	if got := c.InFlight(); got != 0 {
		t.Fatalf("InFlight after stress = %d, want 0", got)
	}
}

func TestIdleCompactorRowAndSessionGuards(t *testing.T) {
	base := time.Date(2026, 11, 27, 13, 0, 0, 0, time.UTC)
	now := base.Add(15 * time.Minute)
	d := newIdleDesk()
	id := "agy-11111111-2222-3333-4444-555555555555"

	readyRow := func(id string) proto.Session {
		return proto.Session{
			SessionID: id, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base,
		}
	}

	cases := []struct {
		name  string
		setup func() (proto.Session, func())
	}{
		{"working", func() (proto.Session, func()) {
			r := readyRow(id)
			r.Status = proto.StatusWorking
			return r, nil
		}},
		{"blocked", func() (proto.Session, func()) {
			r := readyRow(id)
			r.Status = proto.StatusBlocked
			return r, nil
		}},
		{"starting", func() (proto.Session, func()) { r := readyRow(id); r.Starting = true; return r, nil }},
		{"archived", func() (proto.Session, func()) { r := readyRow(id); r.Archived = true; return r, nil }},
		{"subagent", func() (proto.Session, func()) { r := readyRow(id); r.IsSubagent = true; return r, nil }},
		{"needs you state", func() (proto.Session, func()) { r := readyRow(id); r.State = proto.StateNeedsYou; return r, nil }},
		{"pending interactions on row", func() (proto.Session, func()) { r := readyRow(id); r.PendingInteractions = 1; return r, nil }},
		{"background working", func() (proto.Session, func()) { r := readyRow(id); r.BackgroundWorking = true; return r, nil }},
		{"background waiting", func() (proto.Session, func()) { r := readyRow(id); r.BackgroundWaiting = true; return r, nil }},
		{"background tasks list", func() (proto.Session, func()) {
			r := readyRow(id)
			r.Background = []proto.BackgroundTask{{ID: "bg1"}}
			return r, nil
		}},
		{"woke by task", func() (proto.Session, func()) { r := readyRow(id); r.WokeByTask = true; return r, nil }},
		{"loop active", func() (proto.Session, func()) {
			r := readyRow(id)
			r.Loop = &proto.LoopInfo{Prompt: "watch"}
			return r, nil
		}},
		{"running subagent", func() (proto.Session, func()) {
			r := readyRow(id)
			r.Subagents = []proto.Subagent{{ID: "s1", Running: true}}
			return r, nil
		}},
		{"running workflow", func() (proto.Session, func()) {
			r := readyRow(id)
			r.Workflows = []proto.Workflow{{TaskID: "w1", Running: true}}
			return r, nil
		}},
		{"queued messages", func() (proto.Session, func()) {
			r := readyRow(id)
			r.Queued = []string{"wait"}
			return r, nil
		}},
		{"kept by its owner", func() (proto.Session, func()) {
			d.guarded[id] = true
			return readyRow(id), func() { delete(d.guarded, id) }
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row, cleanup := tc.setup()
			if cleanup != nil {
				defer cleanup()
			}
			if match := d.ready("agy", row, now, true); match.Threshold() != 0 {
				t.Fatalf("guard %q unexpectedly allowed compaction: %+v", tc.name, match)
			}
		})
	}

	// Clean session is ready once all guards clear.
	if match := d.ready("agy", readyRow(id), now, true); match.Threshold() != 200_000 {
		t.Fatalf("clean session match = %+v, want Threshold=200000", match)
	}
}

func TestIdleCompactorClockRollbackClampsSafeIdleSince(t *testing.T) {
	base := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	s1 := "agy-clock-rollback-1"

	// Simulate safeIdleSince ahead of wall clock (clock rolled back from +30m to +25m).
	d.mu.Lock()
	d.sessions = map[string]*idleSession[string]{
		s1: {
			host:          "agy",
			safeIdleSince: base.Add(30 * time.Minute),
			lastRowTime:   base,
			lastTokens:    240_000,
		},
	}
	d.mu.Unlock()

	now := base.Add(25 * time.Minute)
	row := proto.Session{SessionID: s1, Status: proto.StatusDone, Rev: 3, ContextTokens: 240_000, UpdatedAt: base}
	if match := d.ready("agy", row, now, true); match.Threshold() != 0 {
		t.Fatalf("clock rollback fell back to older row.UpdatedAt and triggered instant compaction: %+v", match)
	}
	snap, ok := d.Snapshot(s1)
	if !ok || !snap.SafeIdleSince().Equal(now) {
		t.Fatalf("SafeIdleSince after rollback = (%v, %v), want %v", snap.SafeIdleSince(), ok, now)
	}
}

func TestIdleCompactorMaxAgeBoundsAndClockEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	d.policy = assistantwire.AgyIdleCompaction{
		Enabled:                true,
		IdleMinutes:            10,
		ContextTokens:          150_000,
		AssistantIdleMinutes:   10,
		AssistantContextTokens: 150_000,
		MainCompactWindow:      400_000,
	}
	d.assistants["recent"] = true
	d.assistants["weekOld"] = true
	d.assistants["warmOld"] = true
	d.assistants["warmRecent"] = true

	readyAt := func(row proto.Session, at time.Time, proactive bool) bool {
		return d.ready("agy", row, at, proactive).Threshold() != 0
	}

	recentRow := proto.Session{SessionID: "recent", Status: proto.StatusDone, ContextTokens: 180_000, UpdatedAt: now.Add(-15 * time.Minute)}
	exactMaxRow := proto.Session{SessionID: "exactMax", Status: proto.StatusDone, ContextTokens: 180_000, UpdatedAt: now.Add(-24 * time.Hour)}
	justOverRow := proto.Session{SessionID: "justOver", Status: proto.StatusDone, ContextTokens: 180_000, UpdatedAt: now.Add(-24*time.Hour - time.Second)}
	weekOldRow := proto.Session{SessionID: "weekOld", Status: proto.StatusDone, ContextTokens: 220_000, UpdatedAt: now.Add(-170 * time.Hour)}
	noStampRow := proto.Session{SessionID: "noStamp", Status: proto.StatusDone, ContextTokens: 220_000}
	warmOldRow := proto.Session{SessionID: "warmOld", Status: proto.StatusDone, ContextTokens: 450_000, UpdatedAt: now.Add(-72 * time.Hour)}
	warmRecentRow := proto.Session{SessionID: "warmRecent", Status: proto.StatusDone, ContextTokens: 450_000, UpdatedAt: now.Add(-2 * time.Minute)}

	if !readyAt(recentRow, now, true) {
		t.Fatal("recent idle session (15m) should be eligible")
	}
	if !readyAt(exactMaxRow, now, true) {
		t.Fatal("session at exact 24h max idle age boundary should be eligible")
	}
	if readyAt(justOverRow, now, true) {
		t.Fatal("session past 24h max idle age (24h+1s) must be skipped by proactive sweep")
	}
	if readyAt(weekOldRow, now, true) {
		t.Fatal("multi-day-old dormant session (170h) must be skipped by proactive sweep")
	}
	if !readyAt(weekOldRow, now, false) {
		t.Fatal("pre-input compaction (proactive=false) must still allow resuming dormant session")
	}
	if readyAt(warmOldRow, now, true) {
		t.Fatal("72h-old assistant session over warm threshold must be skipped by both warm and idle branches")
	}
	if readyAt(noStampRow, now.Add(15*time.Minute), true) {
		t.Fatal("session with missing UpdatedAt must be skipped by proactive sweep")
	}
	if !readyAt(warmRecentRow, now, true) {
		t.Fatal("warm compaction regressed for recent assistant conversation over MainCompactWindow")
	}

	// Wall-clock rollback on a 72h-old dormant session must NOT turn it into a fresh idle session.
	d.mu.Lock()
	d.sessions["weekOld"] = &idleSession[string]{
		host:          "agy",
		safeIdleSince: now.Add(10 * time.Minute),
		lastRowTime:   weekOldRow.UpdatedAt,
		lastTokens:    220_000,
	}
	d.mu.Unlock()
	if readyAt(weekOldRow, now, true) {
		t.Fatal("dormant session became ready on clock rollback")
	}
	if readyAt(weekOldRow, now.Add(15*time.Minute), true) {
		t.Fatal("dormant session became proactively ready 15m after clock rollback")
	}

	// Future row.UpdatedAt (clock rolled back before UpdatedAt) must wait until clock catches up + IdleMinutes.
	futureAt := now.Add(5 * time.Minute)
	futureRow := proto.Session{SessionID: "future", Status: proto.StatusDone, ContextTokens: 200_000, UpdatedAt: futureAt}
	d.mu.Lock()
	d.sessions["future"] = &idleSession[string]{
		host:          "agy",
		safeIdleSince: now.Add(-20 * time.Minute),
		lastRowTime:   futureAt,
		lastTokens:    200_000,
	}
	d.mu.Unlock()
	if readyAt(futureRow, now, true) {
		t.Fatal("session with future UpdatedAt must not proactively compact before now reaches UpdatedAt")
	}
	if !readyAt(futureRow, futureAt.Add(10*time.Minute), true) {
		t.Fatal("session should compact once clock passes UpdatedAt + IdleMinutes")
	}

	// Max configurable IdleMinutes (1440m = 24h) retains a 1h grace window (24h..25h) and skips past 25h.
	d.policy = assistantwire.AgyIdleCompaction{
		Enabled:       true,
		IdleMinutes:   assistantwire.MaxAgyIdleAutoCompactMinutes,
		ContextTokens: 150_000,
	}
	maxIdleRow := proto.Session{SessionID: "maxIdle", Status: proto.StatusDone, ContextTokens: 200_000, UpdatedAt: now}
	if readyAt(maxIdleRow, now.Add(24*time.Hour-time.Minute), true) {
		t.Fatal("IdleMinutes=1440 ready before 24h elapsed")
	}
	if !readyAt(maxIdleRow, now.Add(24*time.Hour), true) {
		t.Fatal("IdleMinutes=1440 should be ready at 24h")
	}
	if !readyAt(maxIdleRow, now.Add(24*time.Hour+30*time.Minute), true) {
		t.Fatal("IdleMinutes=1440 should remain eligible during its 1h grace window")
	}
	if !readyAt(maxIdleRow, now.Add(25*time.Hour), true) {
		t.Fatal("IdleMinutes=1440 should remain eligible at exact 25h upper boundary")
	}
	if readyAt(maxIdleRow, now.Add(25*time.Hour+time.Second), true) {
		t.Fatal("IdleMinutes=1440 must be skipped past its 25h upper boundary")
	}
}

func TestIdleCompactorPruneNilHostOrphanAndTOCTOUABAGuard(t *testing.T) {
	base := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	var c IdleCompactor[string]
	const h1 = "agy"

	// An entry no connection was recorded for is reported gone, and dropped when nothing owns it.
	orphanID := "agy-orphan"
	c.mu.Lock()
	c.sessions = map[string]*idleSession[string]{
		orphanID: {attempted: true},
	}
	c.mu.Unlock()
	if _, gone := c.Reconcile(nil); len(gone) != 1 || gone[0].ID() != orphanID || gone[0].Host() != "" {
		t.Fatalf("Reconcile reported %+v gone, want the orphan entry alone", gone)
	} else {
		c.Drop(gone)
	}
	if _, kept := c.Snapshot(orphanID); kept {
		t.Fatal("nil-host orphan entry was not pruned")
	}

	// Unlock/relock TOCTOU generation & pointer guard prevents deleting updated or ABA-recreated state.
	toctouID := "agy-toctou"
	orig := &idleSession[string]{host: h1, gen: 1}
	c.mu.Lock()
	c.sessions[toctouID] = orig
	c.mu.Unlock()
	staleCand := IdleCandidate[string]{id: toctouID, host: h1, state: orig, gen: orig.gen}

	// Same pointer mutated (gen bumped by MarkAttempt) must NOT be deleted by stale candidate.
	c.Begin(h1, toctouID, IdleMatch{}, false, base)
	c.Drop([]IdleCandidate[string]{staleCand})
	c.mu.Lock()
	afterGenBump := c.sessions[toctouID]
	c.mu.Unlock()
	if afterGenBump != orig || !afterGenBump.attempted {
		t.Fatalf("stale prune candidate deleted gen-bumped entry: %+v", afterGenBump)
	}

	// ABA pointer replacement with the same host and same gen=1 must NOT be deleted by stale candidate.
	recreated := &idleSession[string]{host: h1, gen: 1, attempted: true}
	c.mu.Lock()
	c.sessions[toctouID] = recreated
	c.mu.Unlock()
	c.Drop([]IdleCandidate[string]{staleCand})
	c.mu.Lock()
	afterABA := c.sessions[toctouID]
	c.mu.Unlock()
	if afterABA != recreated {
		t.Fatalf("stale prune candidate deleted ABA-replaced entry: %+v", afterABA)
	}

	// Exact pointer + gen match deletes cleanly.
	c.Drop([]IdleCandidate[string]{{id: toctouID, host: h1, state: recreated, gen: recreated.gen}})
	if _, afterExact := c.Snapshot(toctouID); afterExact {
		t.Fatal("exact candidate failed to delete entry")
	}

	// A session its connection no longer lists is only reported: it stays latched until the caller, which knows whether
	// the runtime is reconnecting, drops it.
	reconnID := "agy-reconn-session"
	c.Begin("agy-reconn", reconnID, IdleMatch{}, false, base)
	gone := c.Unlisted("agy-reconn", map[string]bool{"another": true})
	if snap, ok := c.Snapshot(reconnID); len(gone) != 1 || gone[0].Host() != "agy-reconn" || !ok || !snap.Attempted() {
		t.Fatalf("Unlisted = %+v and left (%+v, %v), want the session reported and its latch kept", gone, snap, ok)
	}
	if other := c.Unlisted(h1, nil); len(other) != 0 {
		t.Fatalf("another connection's list reported %+v gone", other)
	}
	c.Drop(gone)
	if _, ok := c.Snapshot(reconnID); ok {
		t.Fatal("Drop failed to forget the unowned session")
	}
}

func TestIdleCompactorAdoptsOnlyAnUnchangedMove(t *testing.T) {
	now := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	var c IdleCompactor[string]
	c.Begin("agy", "s1", IdleMatch{}, false, now)
	if moved, gone := c.Reconcile(map[string]string{"s1": "agy"}); len(moved)+len(gone) != 0 {
		t.Fatalf("a session on its own connection was out of step: %+v %+v", moved, gone)
	}
	moved, gone := c.Reconcile(map[string]string{"s1": "agy-alt"})
	if len(moved) != 1 || moved[0].Host() != "agy-alt" || len(gone) != 0 {
		t.Fatalf("Reconcile = %+v %+v, want s1 moved to agy-alt", moved, gone)
	}
	c.Begin("agy-new", "s1", IdleMatch{}, false, now) // a newer owner while the caller checked the move
	c.Adopt(moved)
	if snap, _ := c.Snapshot("s1"); snap.Host() != "agy-new" {
		t.Fatalf("a late move put the session back on %q", snap.Host())
	}
	moved, _ = c.Reconcile(map[string]string{"s1": "agy-alt"})
	c.Adopt(moved)
	if snap, _ := c.Snapshot("s1"); snap.Host() != "agy-alt" || !snap.Attempted() {
		t.Fatalf("an unchanged move left %+v, want agy-alt with its latch", snap)
	}
}

func TestIdleCompactorRecordFailureAndSuccessStaleOwnerRollback(t *testing.T) {
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	const h1, h2 = "agy", "agy-alt" // h2 has already taken over ownership from h1
	s1 := "agy-stale-owner"

	row := proto.Session{SessionID: s1, Status: proto.StatusDone, Rev: 5, ContextTokens: 240_000, UpdatedAt: base}

	// 1. Stale-owner failure after host takeover rolls back cleanly without cooldown.
	attempt := d.begin(h1, s1, base, true)
	d.observe(h2, row, base)
	d.settle(s1, attempt, true, base, errIdleTransient, base)
	snap, _ := d.Snapshot(s1)
	if snap.Host() != h2 || snap.Attempted() || !snap.LastAttempt().IsZero() || snap.AttemptToken() != 0 || snap.WarmAttempt() {
		t.Fatalf("stale-owner failure after host takeover did not roll back cleanly: %+v", snap)
	}

	// Late failure with older attemptToken is a strict no-op when newer owner has an active attempt.
	oldAttempt := d.begin(h1, s1, base, true)
	tNew := base.Add(time.Minute)
	newAttempt := d.begin(h2, s1, tNew, false)
	d.settle(s1, oldAttempt, true, base, errIdleTransient, tNew.Add(time.Second))
	snap, _ = d.Snapshot(s1)
	if snap.Host() != h2 || !snap.Attempted() || !snap.LastAttempt().Equal(tNew) || snap.AttemptToken() != newAttempt.Token() || snap.WarmAttempt() {
		t.Fatalf("stale-owner late failure clobbered newer owner attempt: %+v", snap)
	}

	// 2. Stale-owner success after host takeover rolls back without persisting compacted watermark.
	d.mu.Lock()
	d.sessions[s1] = &idleSession[string]{host: h1, gen: 1}
	d.mu.Unlock()
	attempt = d.begin(h1, s1, base, true)
	d.observe(h2, row, base)
	d.settle(s1, attempt, true, base, nil, base)
	snap, _ = d.Snapshot(s1)
	if snap.Host() != h2 || snap.Attempted() || !snap.LastAttempt().IsZero() || snap.AttemptToken() != 0 || snap.WarmAttempt() || !snap.CompactedRowAt().IsZero() {
		t.Fatalf("stale-owner success after host takeover left attempt latched: %+v", snap)
	}
	if d.saved[s1].Compacted() {
		t.Fatal("stale-owner success persisted compactedRowAt")
	}
	// Subsequent activity + idle on h2 must be eligible for auto-compaction again.
	h2WorkAt := base.Add(10 * time.Minute)
	d.observe(h2, proto.Session{
		SessionID: s1, Status: proto.StatusWorking, Rev: 6, ContextTokens: 245_000, UpdatedAt: h2WorkAt,
	}, h2WorkAt)
	if match := d.ready(h2, proto.Session{
		SessionID: s1, Status: proto.StatusDone, Rev: 7, ContextTokens: 245_000, UpdatedAt: h2WorkAt,
	}, h2WorkAt.Add(4*time.Hour), true); match.Threshold() == 0 {
		t.Fatal("h2 remained wedged and not ready for idle compaction after stale-owner success")
	}

	// Late success with older attemptToken is a strict no-op when newer owner has an active attempt.
	oldAttempt = d.begin(h1, s1, base, true)
	newAttempt = d.begin(h2, s1, tNew, false)
	d.settle(s1, oldAttempt, true, base, nil, base)
	snap, _ = d.Snapshot(s1)
	if snap.Host() != h2 || !snap.Attempted() || !snap.LastAttempt().Equal(tNew) || snap.AttemptToken() != newAttempt.Token() || snap.WarmAttempt() {
		t.Fatalf("stale-owner late success clobbered newer owner attempt: %+v", snap)
	}

	// Active owner h2 recording success clears attemptToken and persists compactedRowAt.
	afterWork := base.Add(10 * time.Minute)
	d.settle(s1, newAttempt, false, afterWork, nil, afterWork)
	snap, _ = d.Snapshot(s1)
	if snap.AttemptToken() != 0 || !snap.Attempted() || !snap.CompactedRowAt().Equal(afterWork) {
		t.Fatalf("active owner success state = %+v, want attemptToken=0 attempted=true compactedRowAt=%v", snap, afterWork)
	}
	if m := d.saved[s1]; !m.Compacted() || !m.CompactedAt().Equal(afterWork) {
		t.Fatalf("persisted markers = %+v, want compacted at %v", m, afterWork)
	}
}

// A compaction still unconfirmed, and one confirmed with no activity since, keep the session from another however long
// it takes: no retry delay ends either.
func TestIdleCompactorNeverRepeatsAnUnconfirmedCompaction(t *testing.T) {
	base := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	row := proto.Session{SessionID: "agy-latched", Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}
	started := base.Add(10 * time.Minute)
	match := d.ready("agy", row, started, true)
	if match.Threshold() == 0 {
		t.Fatal("the idle session is not ready")
	}
	attempt := d.Begin("agy", row.SessionID, match, false, started)
	again := func(what string) {
		t.Helper()
		for _, after := range []time.Duration{0, RetryCooldown, RetryCooldownMax} {
			for _, proactive := range []bool{true, false} {
				if m := d.ready("agy", row, started.Add(after), proactive); m.Threshold() != 0 {
					t.Fatalf("%s: matched again %s later: %+v", what, after, m)
				}
			}
		}
	}
	again("unconfirmed")
	d.settle(row.SessionID, attempt, false, base, nil, started.Add(time.Minute))
	again("confirmed")
}

func TestIdleCompactorWatermarksBackoffAndUncompactableLifecycle(t *testing.T) {
	base := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	d.policy = assistantwire.AgyIdleCompaction{
		Enabled:       true,
		IdleMinutes:   1,
		ContextTokens: 200_000,
	}
	const h, id = "agy", "agy-lifecycle"
	row := proto.Session{SessionID: id, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}

	// Transient failures follow exponential backoff (5m, 10m, 20m) and reset on newer row activity.
	attemptAt := base.Add(time.Minute)
	for i, wait := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		a := d.Begin(h, id, IdleMatch{rowAt: base}, false, attemptAt)
		d.settle(id, a, false, base, errIdleTransient, attemptAt)
		if match := d.ready(h, row, attemptAt.Add(wait-time.Second), true); match.Threshold() != 0 {
			t.Fatalf("failure %d ready before backoff %s elapsed", i+1, wait)
		}
		attemptAt = attemptAt.Add(wait)
		if match := d.ready(h, row, attemptAt, true); match.Threshold() == 0 {
			t.Fatalf("failure %d not ready at backoff %s", i+1, wait)
		}
	}

	// New activity resets backoff immediately once idle again.
	active := attemptAt.Add(time.Minute)
	row.Rev, row.UpdatedAt = 2, active
	d.observe(h, row, active)
	if snap, _ := d.Snapshot(id); snap.Failures() != 0 || !snap.LastAttempt().IsZero() {
		t.Fatalf("activity did not reset failure backoff: %+v", snap)
	}

	// Permanent unreadable failure latches and persists uncompactable; skips even past 24h.
	a := d.Begin(h, id, IdleMatch{rowAt: active}, false, active.Add(time.Minute))
	d.settle(id, a, false, active, errIdleUnreadable, active.Add(time.Minute))
	if m := d.saved[id]; !m.Unreadable() || !m.UnreadableAt().Equal(active) {
		t.Fatalf("persisted uncompactable = %+v, want at %v", m, active)
	}
	if match := d.ready(h, row, active.Add(24*time.Hour), true); match.Threshold() != 0 {
		t.Fatal("uncompactable session remained ready")
	}

	// Advancing UpdatedAt clears uncompactable and its persisted marker.
	moved := active.Add(25 * time.Hour)
	row.Rev, row.UpdatedAt = 3, moved
	d.observe(h, row, moved)
	if d.saved[id].Unreadable() {
		t.Fatal("persisted uncompactable not cleared after UpdatedAt advanced")
	}

	// Compacted watermark survives <=5s post-compact settlement and clears past >5s or on StatusWorking.
	a = d.Begin(h, id, IdleMatch{rowAt: moved}, false, moved.Add(time.Minute))
	d.settle(id, a, false, moved, nil, moved.Add(time.Minute))
	trailing := row
	trailing.UpdatedAt = moved.Add(5 * time.Second)
	d.observe(h, trailing, moved.Add(10*time.Minute))
	if snap, _ := d.Snapshot(id); !snap.Attempted() {
		t.Fatal("trailing <=5s timestamp cleared compacted latch")
	}
	newer := row
	newer.UpdatedAt = moved.Add(6 * time.Second)
	d.observe(h, newer, moved.Add(10*time.Minute))
	if snap, _ := d.Snapshot(id); snap.Attempted() || d.saved[id].Compacted() {
		t.Fatalf("activity >5s past compacted watermark did not clear latch/persisted marker: %+v", snap)
	}

	// Quota failure defers to account cooldown without incrementing per-session failure counter.
	a = d.begin(h, id, moved.Add(11*time.Minute), false)
	d.settle(id, a, false, newer.UpdatedAt, errIdleQuota, moved.Add(11*time.Minute))
	if snap, _ := d.Snapshot(id); snap.Failures() != 0 || !snap.LastAttempt().IsZero() {
		t.Fatalf("quota failure incremented session backoff instead of deferring to quota gate: %+v", snap)
	}
	// So does any failure of the account's recovery probe.
	probe := d.Begin(h, id, IdleMatch{}, true, moved.Add(12*time.Minute))
	d.settle(id, probe, false, newer.UpdatedAt, errIdleTransient, moved.Add(12*time.Minute))
	if snap, _ := d.Snapshot(id); snap.Failures() != 0 || !snap.LastAttempt().IsZero() {
		t.Fatalf("failed probe incremented session backoff: %+v", snap)
	}
}

func TestIdleLimitsMainLeadsOnlyAndExplicitInput(t *testing.T) {
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	mainID, sideID, taskID := "agy-main", "agy-side", "agy-task"
	d.assistants[mainID] = true
	d.assistants[sideID] = true
	d.policy = assistantwire.AgyIdleCompaction{
		Enabled:                true,
		IdleMinutes:            10,
		ContextTokens:          200_000,
		AssistantIdleMinutes:   10,
		AssistantContextTokens: 200_000,
		AssistantMainLeadsOnly: true,
		MainCompactWindow:      400_000,
		MainCompactSessions:    []string{mainID},
	}

	// Side assistant chat skips long-idle backstop proactively, but keeps warm & pre-input triggers.
	sideLimits := d.limits(sideID)
	if !sideLimits.skipIdleBackstop || sideLimits.warmTokens != 400_000 {
		t.Fatalf("side limits = %+v, want skipIdleBackstop=true warmTokens=400000", sideLimits)
	}
	sideRow := proto.Session{SessionID: sideID, Status: proto.StatusDone, ContextTokens: 250_000, UpdatedAt: base}
	if match := d.ready("agy", sideRow, base.Add(15*time.Minute), true); match.Threshold() != 0 {
		t.Fatalf("main-leads-only failed to skip proactive idle backstop for side chat: %+v", match)
	}
	if match := d.ready("agy", sideRow, base.Add(15*time.Minute), false); match.Threshold() == 0 {
		t.Fatal("pre-input compaction must still work for side chat under main-leads-only")
	}
	if d.limits(mainID).skipIdleBackstop {
		t.Fatal("main session must not skip idle backstop")
	}

	// An input that asks for the compaction replaces the size and time thresholds, once: the latch still holds.
	taskRow := proto.Session{
		SessionID: taskID, Status: proto.StatusIdle, Rev: 1, UpdatedAt: base, ContextTokens: 90_000, ContextWindow: 100_000,
	}
	explicit := func(row proto.Session, now time.Time) IdleMatch {
		match, sample := d.Match("agy", ExplicitIdleLimits(row).Look(row, 0, now, false), true, false, d.saved[taskID])
		d.save(taskID, sample)
		return match
	}
	match := explicit(taskRow, base)
	if match.Threshold() != 90_000 || match.Warm() {
		t.Fatalf("explicit match = %+v, want the row's own tokens", match)
	}
	d.settle(taskID, d.Begin("agy", taskID, match, false, base), false, base, nil, base)
	d.observe("agy", taskRow, base) // full for its small model, though below the automatic threshold
	if match := explicit(taskRow, base); match.Threshold() != 0 {
		t.Fatalf("compacted session matched again: %+v", match)
	}
	// Reset latch by advancing row time past 5s settlement grace so explicit retry is eligible.
	taskRow.Rev, taskRow.UpdatedAt = 2, base.Add(10*time.Second)
	if match := explicit(taskRow, base.Add(10*time.Second)); match.Threshold() == 0 {
		t.Fatal("new activity did not rearm the explicit compaction")
	}
}

// Migrated from server/internal/node/agy_idle_compact_test.go (TestAgyWarmCompactionRequiresRecentSafeIdle).
func TestIdleCompactorWarmRequiresRecentSafeIdle(t *testing.T) {
	base := time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	id := "agy-warm-recent"
	d.policy = assistantwire.AgyIdleCompaction{
		Enabled:             true,
		MainCompactWindow:   150_000,
		MainCompactSessions: []string{id},
	}

	row := proto.Session{SessionID: id, Status: proto.StatusDone, Rev: 2, ContextTokens: 150_000, UpdatedAt: base}
	d.guarded[id] = true
	d.observe("agy", row, base)
	if snap, ok := d.Snapshot(id); !ok || !snap.LastRowTime().Equal(base) || !snap.SafeIdleSince().IsZero() {
		t.Fatalf("guarded row state = (%+v, %v), want lastRowTime=%v and zero safeIdleSince", snap, ok, base)
	}
	ready := func(delta time.Duration) bool {
		return d.ready("agy", row, base.Add(delta), true).Threshold() != 0
	}
	if ready(time.Minute) {
		t.Fatal("compaction was eligible while an interaction was pending")
	}
	delete(d.guarded, id)
	if !ready(time.Minute) {
		t.Fatal("once the guard clears, the soft threshold should apply at once, below the backstop's token threshold too")
	}
	if ready(WarmCompactMaxAge + time.Second) {
		t.Fatal("a stale turn should wait for the idle backstop")
	}
}

// TestIdleCompactorAssistantWarmWindowBackstopAlignment pins the timing order behind cold-restart compaction risk:
// the turn-end warm window (WarmCompactMaxAge) closes far before the assistant idle backstop
// (DefaultAssistantIdleAutoCompactMinutes), so a missed warm window waits for the backstop. The runtime's observed
// idle-process reclaim (~25 minutes) is external to this repository; without reclaim/compaction hit-rate evidence we
// do not move the defaults. The age-independent pre-input hard-limit gate still compacts before the next message.
func TestIdleCompactorAssistantWarmWindowBackstopAlignment(t *testing.T) {
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	id := "agy-assistant-align"
	d.assistants[id] = true
	policy := assistantwire.DefaultAgyIdleCompaction()
	policy.MainCompactWindow = 400_000
	d.policy = policy

	row := proto.Session{SessionID: id, Status: proto.StatusDone, Rev: 2, ContextTokens: 400_000, UpdatedAt: base}
	working := row
	working.Status = proto.StatusWorking
	working.Rev = 1
	if d.observe("agy", working, base) || !d.observe("agy", row, base) {
		t.Fatal("only the end of the turn at the soft window is due a compaction at once")
	}

	limits := d.limits(id)
	if !limits.assistant || limits.thresholds.IdleMinutes != assistantwire.DefaultAssistantIdleAutoCompactMinutes {
		t.Fatalf("limits=%+v, want assistant default %d minutes", limits, assistantwire.DefaultAssistantIdleAutoCompactMinutes)
	}
	matchAt := func(after time.Duration) IdleMatch {
		return d.ready("agy", row, base.Add(after), true)
	}
	if m := matchAt(0); !m.Warm() || m.Threshold() != 400_000 {
		t.Fatalf("turn-end match warm=%v threshold=%d, want warm 400000", m.Warm(), m.Threshold())
	}
	if m := matchAt(WarmCompactMaxAge - time.Second); !m.Warm() {
		t.Fatalf("warm match at %s: warm=%v, want true", WarmCompactMaxAge-time.Second, m.Warm())
	}
	if m := matchAt(WarmCompactMaxAge + time.Second); m.Threshold() != 0 {
		t.Fatalf("at %s threshold=%d, want 0 until the idle backstop", WarmCompactMaxAge+time.Second, m.Threshold())
	}
	backstop := time.Duration(assistantwire.DefaultAssistantIdleAutoCompactMinutes) * time.Minute
	if m := matchAt(backstop - time.Second); m.Threshold() != 0 {
		t.Fatalf("one second before backstop threshold=%d, want 0", m.Threshold())
	}
	if m := matchAt(backstop); m.Warm() || m.Threshold() != limits.thresholds.ContextTokens {
		t.Fatalf("backstop match warm=%v threshold=%d, want backstop %d", m.Warm(), m.Threshold(), limits.thresholds.ContextTokens)
	}
	if !preInputDue(900_000, 1_000_000) || preInputDue(400_000, 1_000_000) {
		t.Fatal("pre-input hard-limit gate did not behave at the documented share")
	}
	if WarmCompactMaxAge >= time.Duration(assistantwire.DefaultAgyIdleAutoCompactMinutes)*time.Minute {
		t.Fatalf("warm window %s is not before the task backstop", WarmCompactMaxAge)
	}
	if WarmCompactMaxAge >= backstop {
		t.Fatalf("warm window %s is not before the assistant backstop %s", WarmCompactMaxAge, backstop)
	}
}

// Migrated from server/internal/node/agy_idle_compact_test.go (TestAgyWarmCompactionSharesBackoffWithIdleBackstop).
func TestIdleCompactorWarmSharesBackoffWithIdleBackstop(t *testing.T) {
	base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	id := "agy-warm-backoff"
	d.assistants[id] = true
	d.policy = assistantwire.AgyIdleCompaction{
		Enabled:              true,
		AssistantIdleMinutes: 2,
		MainCompactWindow:    400_000,
		MainCompactSessions:  []string{id},
	}

	// First observation marks the conversation as running so the subsequent StatusDone row triggers turn-end warm compaction.
	row := proto.Session{SessionID: id, Status: proto.StatusWorking, Rev: 1, ContextTokens: 400_000, UpdatedAt: base}
	d.observe("agy", row, base)
	row.Status, row.Rev = proto.StatusDone, 2
	if !d.observe("agy", row, base) {
		t.Fatal("the turn's end at the soft window started nothing")
	}
	attempts := 0
	runAt := func(after time.Duration) {
		if d.compact("agy", row, base.Add(after), true, errIdleTransient) {
			attempts++
		}
	}
	runAt(0)
	if snap, _ := d.Snapshot(id); attempts != 1 || snap.Failures() != 1 {
		t.Fatalf("warm attempt at turn end did not fail cleanly: attempts=%d snap=%+v", attempts, snap)
	}
	for _, check := range []struct {
		at   time.Duration
		want int
	}{
		{time.Minute, 1},
		{5*time.Minute - time.Second, 1},
		{5 * time.Minute, 2},
		{15*time.Minute - time.Second, 2},
		{15 * time.Minute, 3},
	} {
		if runAt(check.at); attempts != check.want {
			t.Fatalf("at %s got %d compaction attempts, want %d", check.at, attempts, check.want)
		}
	}
}

// Migrated from server/internal/node/agy_idle_compact_test.go (TestAgyIdleAutoCompactFailedStartsBackOff).
func TestIdleCompactorRunCompactionFailedStartsBackOff(t *testing.T) {
	base := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	id := "agy-backoff-task"
	d.policy = assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000}
	row := proto.Session{SessionID: id, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}
	d.observe("agy", row, base)

	attempts := 0
	runAt := func(at time.Time, want int) {
		t.Helper()
		if d.compact("agy", row, at, true, errIdleTransient) {
			attempts++
		}
		if attempts != want {
			t.Fatalf("compaction attempts at %s after start = %d, want %d", at.Sub(base), attempts, want)
		}
	}

	failedAt := base.Add(time.Minute)
	runAt(failedAt, 1)
	for i, wait := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		runAt(failedAt.Add(wait-time.Minute), i+1)
		failedAt = failedAt.Add(wait)
		runAt(failedAt, i+2)
	}

	// New activity lets the session compact once idle again, even within its old cooldown.
	active := failedAt.Add(time.Minute)
	row.Rev, row.UpdatedAt = 2, active
	d.observe("agy", row, active)
	failedAt = active.Add(time.Minute)
	runAt(failedAt, 5)
	runAt(failedAt.Add(4*time.Minute), 5)
	runAt(failedAt.Add(5*time.Minute), 6)
}

// Migrated from server/internal/node/agy_idle_compact_test.go (TestAgyIdleAutoCompactPermanentUnreadableSkipsUntilActivityOrReset).
func TestIdleCompactorPermanentUnreadableSkipsUntilActivityOrReset(t *testing.T) {
	base := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		err  *rpc.Error
	}{
		{
			name: "failed_to_read_session",
			err:  &rpc.Error{Code: "failed", Message: "Failed to read session conv-1; retry, or load it with session/load"},
		},
		{
			name: "structured_not_found_session_unreadable",
			err: &rpc.Error{
				Code:    "not_found",
				Message: "conversation cannot be read",
				Data:    []byte(`{"delivered":"none","reason":"session_unreadable"}`),
			},
		},
		{
			name: "invalid_session_text",
			err:  &rpc.Error{Code: "failed", Message: "invalidSession: missing conversation state"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newIdleDesk()
			id := "agy-unreadable-task"
			d.policy = assistantwire.AgyIdleCompaction{Enabled: true, IdleMinutes: 1, ContextTokens: 200_000}
			row := proto.Session{SessionID: id, Status: proto.StatusDone, Rev: 1, ContextTokens: 250_000, UpdatedAt: base}
			d.observe("agy", row, base)

			attempts := 0
			runAt := func(at time.Time, want int) {
				t.Helper()
				if d.compact("agy", row, at, true, tc.err) {
					attempts++
				}
				if attempts != want {
					t.Fatalf("compaction attempts at +%s = %d, want %d", at.Sub(base), attempts, want)
				}
			}

			// First attempt hits permanent unreadable error and latches skip.
			runAt(base.Add(time.Minute), 1)
			if m := d.saved[id]; !m.Unreadable() || !m.UnreadableAt().Equal(base) {
				t.Fatalf("persisted uncompactable = %+v, want RowUpdatedAt=%s", m, base)
			}

			// Even after 6m, 1h, and 24h with unchanged UpdatedAt, no retry is attempted.
			for _, delta := range []time.Duration{6 * time.Minute, time.Hour, 24 * time.Hour} {
				runAt(base.Add(delta), 1)
			}

			// Advancing row.UpdatedAt clears the skip latch and allows retrying once idle again.
			movedAt := base.Add(25 * time.Hour)
			row.Rev, row.UpdatedAt = 2, movedAt
			d.observe("agy", row, movedAt)
			if d.saved[id].Unreadable() {
				t.Fatal("persisted uncompactable not cleared after UpdatedAt advanced")
			}
			runAt(movedAt.Add(time.Minute), 2)
			runAt(movedAt.Add(10*time.Minute), 2)

			// ContextTokens dropping to 0 also clears the skip latch.
			row.Rev, row.ContextTokens = 3, 0
			d.observe("agy", row, movedAt.Add(10*time.Minute))
			if d.saved[id].Unreadable() {
				t.Fatal("persisted uncompactable not cleared after ContextTokens reset to 0")
			}
			row.Rev, row.ContextTokens = 4, 250_000
			d.observe("agy", row, movedAt.Add(10*time.Minute))
			runAt(movedAt.Add(12*time.Minute), 3)
		})
	}
}

// Migrated from server/internal/node/agy_idle_compact_test.go (TestAgyWarmCompactionBeforeInputGuardsAndBoundaries).
func TestIdleCompactorWarmBeforeInputGuardsAndBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	d := newIdleDesk()
	assistantID := "agy-asst-1"
	guestID := "agy-guest-1"
	lowWarmID := "agy-low-warm"
	failID := "agy-fail-warm"
	unreadableID := "agy-unreadable-warm"
	for _, id := range []string{assistantID, guestID, lowWarmID, failID, unreadableID} {
		d.assistants[id] = true
	}
	d.guarded[guestID] = true
	defaultPolicy := assistantwire.AgyIdleCompaction{
		Enabled:                true,
		IdleMinutes:            10,
		ContextTokens:          200_000,
		AssistantIdleMinutes:   30,
		AssistantContextTokens: 300_000,
		MainCompactWindow:      400_000,
	}
	d.policy = defaultPolicy
	row := func(id string, tokens, window int32) proto.Session {
		return proto.Session{SessionID: id, Status: proto.StatusDone, Rev: 1, ContextTokens: tokens, ContextWindow: window, UpdatedAt: base}
	}
	now := base.Add(20 * time.Second)
	starts := 0
	input := func(row proto.Session, err error) {
		if d.compact("agy", row, now, false, err) {
			starts++
		}
	}
	want := func(what string, n int) {
		t.Helper()
		if starts != n {
			t.Fatalf("%s: starts=%d, want %d", what, starts, n)
		}
	}

	// 1. Below warmTokens (399,999 < 400,000) must not compact.
	assistant := row(assistantID, 399_999, 450_000)
	d.observe("agy", assistant, base)
	input(assistant, nil)
	want("below-threshold assistant compacted", 0)

	// 2. Disabled switches and MainCompactWindow == 0 must skip pre-input warm compaction.
	assistant.ContextTokens, assistant.Rev = 420_000, 2
	d.observe("agy", assistant, base)
	for _, policy := range []assistantwire.AgyIdleCompaction{
		{Enabled: false, MainCompactWindow: 400_000},
		{Enabled: true, AssistantOff: true, MainCompactWindow: 400_000},
		{Enabled: true, MainCompactWindow: 0},
	} {
		d.policy = policy
		input(assistant, nil)
		want("compacted against its policy", 0)
	}
	d.policy = defaultPolicy

	// 3. Control commands and empty input must skip pre-input warm compaction.
	for _, cmd := range []string{"", "   ", "/compact", "/COMPACT now", "/clear", "/new", "/exit", "/quit", "/reset"} {
		if !SkipIdleInput(cmd, 0) {
			t.Fatalf("command %q waits for a compaction", cmd)
		}
	}
	if SkipIdleInput("hello", 0) || SkipIdleInput("", 1) {
		t.Fatal("a message or an image skipped the compaction gate")
	}

	// 4. A session its owner keeps (a guest room, a pending interaction) and a working one must skip it.
	input(row(guestID, 450_000, 500_000), nil)
	d.guarded[assistantID] = true
	input(assistant, nil)
	delete(d.guarded, assistantID)
	assistant.Status, assistant.Rev = proto.StatusWorking, 3
	d.observe("agy", assistant, base)
	input(assistant, nil)
	want("guards unexpectedly started pre-input warm compaction", 0)

	// 5. Latch + failure backoff when warmTokens (150k) < AssistantContextTokens (300k).
	d.policy.MainCompactWindow = 150_000
	low, fail := row(lowWarmID, 180_000, 200_000), row(failID, 180_000, 200_000)
	input(low, nil)
	want("lowWarmID first start", 1)
	input(low, nil)
	want("latched lowWarmID compacted again", 1)

	// failID fails transiently and backs off for 5 minutes even with warmTokens < ContextTokens.
	transient := &rpc.Error{Code: "compact_failed", Message: "temporary failure"}
	input(fail, transient)
	want("failID first attempt", 2)
	now = now.Add(4 * time.Minute)
	input(fail, transient)
	want("failID retried during 5m backoff", 2)
	now = now.Add(time.Minute)
	input(fail, transient)
	want("failID after 5m backoff", 3)

	// 6. Permanent unreadable failure latches uncompactable and skips retries even past 1 hour.
	d.policy = defaultPolicy
	unreadable := row(unreadableID, 450_000, 500_000)
	input(unreadable, &rpc.Error{Code: "failed", Message: "Failed to read session " + unreadableID})
	want("unreadableID first attempt", 4)
	now = now.Add(time.Hour)
	input(unreadable, nil)
	want("permanently unreadable session retried compaction", 4)
}

// An input whose caller left still settles its compaction, once the prompt ends.
func TestAwaitIdleInputSettlesAfterTheCallerLeft(t *testing.T) {
	failed := errors.New("compaction failed")
	run := func(ctx context.Context, done, checkpoint chan struct{}) (error, chan struct{}) {
		finished := make(chan struct{})
		return AwaitIdleInput(ctx, done, checkpoint, func() error { close(finished); return failed }), finished
	}
	done, closed := make(chan struct{}), make(chan struct{})
	close(closed)
	if err, _ := run(t.Context(), closed, nil); !errors.Is(err, failed) {
		t.Fatalf("a finished compaction answered %v, want its result", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		ctx        context.Context
		checkpoint chan struct{}
		want       error
	}{{t.Context(), closed, nil}, {canceled, nil, context.Canceled}} {
		err, finished := run(tc.ctx, done, tc.checkpoint)
		if !errors.Is(err, tc.want) {
			t.Fatalf("wait = %v, want %v", err, tc.want)
		}
		select {
		case <-finished:
			t.Fatal("settled while the prompt still ran")
		default:
		}
		close(done)
		<-finished
		done = make(chan struct{})
	}
}

func TestRowExplicitCompactManagedProfile(t *testing.T) {
	ready := proto.Session{
		SessionID: "agy-work-11111111-2222-4333-8444-555555555501", Status: proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{Send: true, IdleCompactIfFull: true},
	}
	if !RowExplicitCompact(ready) || !IsLocalCompactionRuntime("agy", "agy-work", "", false) {
		t.Fatal("a local managed profile cannot compact before an input")
	}
	if IsLocalCompactionRuntime("agy", "agy-remote", "", false) {
		t.Fatal("a remote runtime compacts before an input")
	}
	for name, change := range map[string]func(*proto.Session){
		"no capabilities":    func(s *proto.Session) { s.Capabilities = nil },
		"cannot send":        func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{IdleCompactIfFull: true} },
		"not offered":        func(s *proto.Session) { s.Capabilities = &proto.SessionCapabilities{Send: true} },
		"a terminal":         func(s *proto.Session) { s.PaneID = "w1:p1" },
		"an Assistant's":     func(s *proto.Session) { s.Assistant = true },
		"already compacting": func(s *proto.Session) { s.Compaction = &proto.Compaction{State: proto.CompactionRunning} },
	} {
		row := ready
		if change(&row); RowExplicitCompact(row) {
			t.Errorf("%s: may compact before an input", name)
		}
	}
}
