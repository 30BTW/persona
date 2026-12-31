package codexhome

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// IsCodexAgent reports whether a host agent identifier denotes Codex.
func IsCodexAgent(agent string) bool { return agent == "codex" }

type trackedCodexPane struct {
	appearedAt time.Time // zero for panes already running Codex on the node's first scan
	pid        int
	pidStart   string
	reported   string
	excludedID string // previous session on a restarted pane that must never be guessed again
}

// PaneUpdate is a planned state transition produced by PlanObserve without
// mutating PaneTracker. Call Commit inside PaneBook.CommitScan's atomic commit
// hook so stale or rejected scans never mutate tracker state.
type PaneUpdate struct {
	valid    bool
	lastScan time.Time
	panes    map[string]trackedCodexPane
	idle     map[string]string
}

// PaneTracker records when each Codex pane's current Codex process appeared,
// detects quick restarts in the same pane, tracks stale bindings observed while
// a pane was not running Codex, remembers which live pane rows came from a
// directory rollout guess, and tracks panes whose host confirms Codex is still
// running while identity lookup transiently failed.
// The zero value is ready to use.
type PaneTracker struct {
	mu              sync.Mutex
	initialized     bool
	lastScan        time.Time
	panes           map[string]trackedCodexPane
	idleBound       map[string]string
	guessed         map[string]string // pane -> guessed session id
	unknownIdentity map[string]string // pane -> preserved bound session id on transient lookup failure
}

// PlanObserve computes the next PaneTracker state against the current host scan
// without mutating t. Call Commit only if PaneBook.CommitScan commits this scan.
//
// restarted maps each restarted pane ID to the replaced session ID (or "" when
// none was known). When pidOf supplies a real process start time later than the
// prior scan, appearedAt is tightened to that start time. A transiently missing
// agent_session on the same confirmed PID/startMark is NOT treated as a restart.
func (t *PaneTracker) PlanObserve(
	codex []host.Agent,
	allBound map[string]string,
	starting func(pane string) bool,
	pidOf func(host.Agent) (int, string, time.Time),
	heard map[string]bool,
	now time.Time,
) (update PaneUpdate, restarted map[string]string, left []string) {
	type sample struct {
		pane      string
		pid       int
		pidStart  string
		startTime time.Time
		reported  string
		starting  bool
		bound     string
	}
	samples := make([]sample, 0, len(codex))
	current := make(map[string]bool, len(codex))
	for _, a := range codex {
		if a.PaneID == "" {
			continue
		}
		current[a.PaneID] = true
		pid, start := 0, ""
		var startTime time.Time
		if pidOf != nil {
			pid, start, startTime = pidOf(a)
		}
		isStarting := starting != nil && starting(a.PaneID)
		samples = append(samples, sample{
			pane:      a.PaneID,
			pid:       pid,
			pidStart:  start,
			startTime: startTime,
			reported:  a.SessionID(),
			starting:  isStarting,
			bound:     allBound[a.PaneID],
		})
	}
	idleStarting := make(map[string]bool, len(allBound))
	if starting != nil {
		for pane := range allBound {
			if !current[pane] && starting(pane) {
				idleStarting[pane] = true
			}
		}
	}

	t.mu.Lock()
	first := !t.initialized
	prevScan := t.lastScan
	nextPanes := maps.Clone(t.panes)
	nextIdle := maps.Clone(t.idleBound)
	t.mu.Unlock()

	if nextPanes == nil {
		nextPanes = map[string]trackedCodexPane{}
	}
	if nextIdle == nil {
		nextIdle = map[string]string{}
	}

	baseAppeared := now
	if !prevScan.IsZero() && prevScan.Before(now) {
		baseAppeared = prevScan
	}
	appearedFor := func(startTime time.Time) time.Time {
		if !startTime.IsZero() && startTime.After(baseAppeared) {
			return startTime
		}
		return baseAppeared
	}

	if first {
		for _, s := range samples {
			nextPanes[s.pane] = trackedCodexPane{
				appearedAt: time.Time{},
				pid:        s.pid,
				pidStart:   s.pidStart,
				reported:   s.reported,
			}
		}
	} else {
		for pane := range nextPanes {
			if current[pane] {
				continue
			}
			if heard != nil && !heard[host.ParsePane(pane).Kind] {
				continue
			}
			delete(nextPanes, pane)
			left = append(left, pane)
		}
		slices.Sort(left)
		for _, s := range samples {
			prev, existed := nextPanes[s.pane]
			if !existed {
				excluded := ""
				if !s.starting && s.bound != "" && nextIdle[s.pane] == s.bound {
					if restarted == nil {
						restarted = map[string]string{}
					}
					restarted[s.pane] = s.bound
					excluded = s.bound
				}
				nextPanes[s.pane] = trackedCodexPane{
					appearedAt: appearedFor(s.startTime),
					pid:        s.pid,
					pidStart:   s.pidStart,
					reported:   s.reported,
					excludedID: excluded,
				}
				delete(nextIdle, s.pane)
				continue
			}
			pidChanged := prev.pid > 0 && s.pid > 0 &&
				(s.pid != prev.pid || (prev.pidStart != "" && s.pidStart != "" && s.pidStart != prev.pidStart))
			sameConfirmedProc := prev.pid > 0 && s.pid > 0 && !pidChanged
			reportedChanged := prev.reported != "" && s.reported != prev.reported && (!sameConfirmedProc || s.reported != "")
			if (pidChanged || reportedChanged) && !s.starting {
				excluded := prev.reported
				if excluded == "" {
					excluded = s.bound
				}
				nextPanes[s.pane] = trackedCodexPane{
					appearedAt: appearedFor(s.startTime),
					pid:        s.pid,
					pidStart:   s.pidStart,
					reported:   s.reported,
					excludedID: excluded,
				}
				if restarted == nil {
					restarted = map[string]string{}
				}
				restarted[s.pane] = excluded
				continue
			}
			// Preserve the last valid startMark when a transient read misses it for the same PID.
			if s.pid > 0 {
				if s.pid == prev.pid && s.pidStart == "" {
					// Keep prev.pidStart intact.
				} else {
					prev.pid, prev.pidStart = s.pid, s.pidStart
				}
			}
			if s.reported != "" {
				prev.reported = s.reported
			}
			nextPanes[s.pane] = prev
		}
	}

	for pane := range nextIdle {
		if current[pane] || idleStarting[pane] || allBound[pane] == "" {
			delete(nextIdle, pane)
		}
	}
	for pane, bound := range allBound {
		if bound == "" || current[pane] || idleStarting[pane] {
			continue
		}
		if heard != nil && !heard[host.ParsePane(pane).Kind] {
			continue
		}
		nextIdle[pane] = bound
	}
	return PaneUpdate{
		valid:    true,
		lastScan: now,
		panes:    nextPanes,
		idle:     nextIdle,
	}, restarted, left
}

// Commit atomically applies a previously planned observation together with the
// scan's guessed-row provenance and temporarily-unknown-identity panes.
func (t *PaneTracker) Commit(update PaneUpdate, guessed, unknownIdentity map[string]string) {
	if t == nil || !update.valid {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.initialized = true
	t.lastScan = update.lastScan
	t.panes = maps.Clone(update.panes)
	t.idleBound = maps.Clone(update.idle)
	if len(guessed) == 0 {
		t.guessed = nil
	} else {
		t.guessed = maps.Clone(guessed)
	}
	if len(unknownIdentity) == 0 {
		t.unknownIdentity = nil
	} else {
		t.unknownIdentity = maps.Clone(unknownIdentity)
	}
}

// Observe is a convenience wrapper around PlanObserve + Commit for callers and
// tests that do not coordinate with PaneBook.CommitScan.
func (t *PaneTracker) Observe(
	codex []host.Agent,
	allBound map[string]string,
	starting func(pane string) bool,
	pidOf func(host.Agent) (int, string, time.Time),
	heard map[string]bool,
	now time.Time,
) (restarted map[string]string, left []string) {
	update, restarted, left := t.PlanObserve(codex, allBound, starting, pidOf, heard, now)
	t.mu.Lock()
	guessed := t.guessed
	unknown := t.unknownIdentity
	t.mu.Unlock()
	t.Commit(update, guessed, unknown)
	return restarted, left
}

// AppearedAtFrom returns pane's appearance timestamp from a planned update (or
// from committed state when update is invalid). Zero means the pane existed
// before the node started or is untracked.
func (t *PaneTracker) AppearedAtFrom(update PaneUpdate, pane string) time.Time {
	if pane == "" {
		return time.Time{}
	}
	if update.valid {
		return update.panes[pane].appearedAt
	}
	return t.AppearedAt(pane)
}

// AppearedAt returns when pane's current Codex appeared (zero if it existed
// before the node started or is untracked).
func (t *PaneTracker) AppearedAt(pane string) time.Time {
	if t == nil || pane == "" {
		return time.Time{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.panes[pane].appearedAt
}

// SetExcluded records the replaced public session ID on pane's current process
// generation inside a planned update so subsequent scans refuse to reclaim it.
func (u *PaneUpdate) SetExcluded(pane, id string) {
	if u == nil || !u.valid || pane == "" || id == "" {
		return
	}
	if p, ok := u.panes[pane]; ok {
		p.excludedID = id
		u.panes[pane] = p
	}
}

// ExcludedIDFrom returns the session ID excluded for pane's current process
// generation against update (or committed state when update is invalid).
func (t *PaneTracker) ExcludedIDFrom(update PaneUpdate, pane string) string {
	if pane == "" {
		return ""
	}
	if update.valid {
		return update.panes[pane].excludedID
	}
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.panes[pane].excludedID
}

// AllowRolloutGuessWith checks whether a rollout with session ID candidateID
// and creation timestamp createdAt may be guessed for pane against update (or
// committed state when update is invalid).
func (t *PaneTracker) AllowRolloutGuessWith(update PaneUpdate, pane, candidateID string, createdAt time.Time) bool {
	var state trackedCodexPane
	if update.valid {
		state = update.panes[pane]
	} else if t != nil && pane != "" {
		t.mu.Lock()
		state = t.panes[pane]
		t.mu.Unlock()
	}
	if state.excludedID != "" && candidateID == state.excludedID {
		return false
	}
	if state.appearedAt.IsZero() {
		return true
	}
	if createdAt.IsZero() {
		return false
	}
	return !createdAt.Before(state.appearedAt)
}

// AllowRolloutGuess checks whether a rollout with candidateID and creation
// timestamp createdAt may be guessed for pane against committed tracker state.
func (t *PaneTracker) AllowRolloutGuess(pane, candidateID string, createdAt time.Time) bool {
	return t.AllowRolloutGuessWith(PaneUpdate{}, pane, candidateID, createdAt)
}

// SetGuessed replaces the set of panes whose current session ID came from a
// rollout-directory guess (pane -> session id).
func (t *PaneTracker) SetGuessed(guessed map[string]string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(guessed) == 0 {
		t.guessed = nil
		return
	}
	t.guessed = maps.Clone(guessed)
}

// IsGuessed reports whether session id in pane was assigned only by a fallback guess.
func (t *PaneTracker) IsGuessed(pane, id string) bool {
	if t == nil || pane == "" || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.guessed[pane] == id
}

// Provenance returns a single-lock snapshot of both guessed and
// temporarily-unknown-identity pane maps.
func (t *PaneTracker) Provenance() (guessed, unknown map[string]string) {
	if t == nil {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return maps.Clone(t.guessed), maps.Clone(t.unknownIdentity)
}

// UnknownIdentitySessions returns sorted session IDs whose pane is still
// running Codex according to the terminal host but whose identity lookup
// transiently failed or timed out on the last committed scan.
func (t *PaneTracker) UnknownIdentitySessions() []string {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.unknownIdentity) == 0 {
		return nil
	}
	out := make([]string, 0, len(t.unknownIdentity))
	for _, id := range t.unknownIdentity {
		if id != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
