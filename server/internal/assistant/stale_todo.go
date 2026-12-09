package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// defaultStaleTodoAfter is the first supervisor-review threshold for an open to-do with no Agent, structured wait,
// owner decision, future reminder or other known next check.
const defaultStaleTodoAfter = 24 * time.Hour

const (
	minStaleTodoAfterMinutes = 1
	maxStaleTodoAfterMinutes = 7 * 24 * 60
)

// Later levels are the owner-facing morning/evening briefing and the direct owner escalation. The first 24h signal
// is for the supervisor; only longer-lived lack of a next step is shown to the owner.
const (
	defaultStaleTodoBriefAfter = 72 * time.Hour
	defaultStaleTodoOwnerAfter = 7 * 24 * time.Hour
)

type staleTodoThresholds struct {
	Supervisor time.Duration
	Brief      time.Duration
	Owner      time.Duration
}

// staleTodoEnabled defaults on for existing installations; an explicit false suppresses every stale path, including
// queued signals, briefing rows and owner escalation.
func staleTodoEnabled(v Settings) bool { return v.StaleTodoEnabled == nil || *v.StaleTodoEnabled }

// staleTodoThresholdsOf resolves and validates the complete ladder. Invalid persisted combinations fall back to the
// defaults rather than producing nonsensical ordering; PUT validation prevents new invalid combinations.
func staleTodoThresholdsOf(v Settings) staleTodoThresholds {
	cfg := rawStaleTodoThresholds(v)
	if !validStaleTodoLadder(cfg) {
		return staleTodoThresholds{Supervisor: defaultStaleTodoAfter, Brief: defaultStaleTodoBriefAfter, Owner: defaultStaleTodoOwnerAfter}
	}
	return cfg
}

func rawStaleTodoThresholds(v Settings) staleTodoThresholds {
	cfg := staleTodoThresholds{
		Supervisor: defaultStaleTodoAfter,
		Brief:      defaultStaleTodoBriefAfter,
		Owner:      defaultStaleTodoOwnerAfter,
	}
	if v.StaleTodoAfterMinutes != nil {
		cfg.Supervisor = time.Duration(*v.StaleTodoAfterMinutes) * time.Minute
	}
	if v.StaleTodoBriefAfterMinutes != nil {
		cfg.Brief = time.Duration(*v.StaleTodoBriefAfterMinutes) * time.Minute
	}
	if v.StaleTodoOwnerAfterMinutes != nil {
		cfg.Owner = time.Duration(*v.StaleTodoOwnerAfterMinutes) * time.Minute
	}
	return cfg
}

func validStaleTodoAfterMinutes(n int) bool {
	return n >= minStaleTodoAfterMinutes && n <= maxStaleTodoAfterMinutes
}

func validStaleTodoLadder(cfg staleTodoThresholds) bool {
	return validStaleTodoAfterMinutes(int(cfg.Supervisor/time.Minute)) &&
		validStaleTodoAfterMinutes(int(cfg.Brief/time.Minute)) &&
		validStaleTodoAfterMinutes(int(cfg.Owner/time.Minute)) &&
		cfg.Supervisor <= cfg.Brief && cfg.Brief <= cfg.Owner
}

// staleTodoAfterOf returns the configured supervisor threshold.
func staleTodoAfterOf(v Settings) time.Duration { return staleTodoThresholdsOf(v).Supervisor }

// staleTodoSweepEvery bounds the global inventory and prerequisite reads. Delivery dedup is independent of this
// in-process throttle and remains in the durable supervision fingerprint history.
const staleTodoSweepEvery = 5 * time.Minute

// staleTodoReason explains why deterministic stale-work supervision skipped a to-do. Empty reason means it is a
// candidate. These reasons are intentionally not inferred from prose: an unstructured note saying "wait for X" is
// not a credible wake path, so it stays visible as stale rather than being treated as a structured wait.
type staleTodoSkip string

const (
	staleSkipClosed       staleTodoSkip = "closed"
	staleSkipAsk          staleTodoSkip = "question"
	staleSkipConcern      staleTodoSkip = "concern"
	staleSkipPersonal     staleTodoSkip = "personal"
	staleSkipSomeday      staleTodoSkip = "someday"
	staleSkipAgent        staleTodoSkip = "agent"
	staleSkipReview       staleTodoSkip = "review"
	staleSkipWaitingKind  staleTodoSkip = "waiting_kind"
	staleSkipReminder     staleTodoSkip = "reminder"
	staleSkipResponsible  staleTodoSkip = "responsible"
	staleSkipRuntimeWait  staleTodoSkip = "runtime_wait"
	staleSkipPrerequisite staleTodoSkip = "prerequisite"
	staleSkipSchedule     staleTodoSkip = "scheduled_followup"
)

// staleTodoBaseline returns the newest timestamp that can represent a recorded change to the to-do or its supervision.
// It deliberately excludes review_at, expires_at, last_reviewed_at and review_count: those are the item-lifecycle
// observation clock, renewed even for ordinary unchanged work, and are not a business next step or real progress.
// SeenAt is also excluded. UpdatedAt is used conservatively as the newest ordinary to-do update; it can be refreshed
// by bookkeeping such as workspace/origin/direction writes, so this first version may postpone a stale alert after a
// non-progress edit. A dedicated real-progress ledger (last_real_progress_at) is the follow-up that can remove those
// false negatives without a migration here.
func staleTodoBaseline(t Todo) time.Time {
	at := t.CreatedAt
	for _, candidate := range []*time.Time{t.ReopenedAt, t.RestoredAt} {
		if candidate != nil && candidate.After(at) {
			at = *candidate
		}
	}
	if t.UpdatedAt.After(at) {
		at = t.UpdatedAt
	}
	for _, a := range t.Agents {
		if a.LinkedAt.After(at) {
			at = a.LinkedAt
		}
		if a.ReleasedAt != nil && a.ReleasedAt.After(at) {
			at = *a.ReleasedAt
		}
		if a.DismissedAt != nil && a.DismissedAt.After(at) {
			at = *a.DismissedAt
		}
	}
	if v := t.Supervision; v != nil {
		if v.UpdatedAt.After(at) {
			at = v.UpdatedAt
		}
		if v.FollowedUpAt != nil && v.FollowedUpAt.After(at) {
			at = *v.FollowedUpAt
		}
		if r := triageLatestReview(v); r != nil {
			for _, responseAt := range []time.Time{r.At, r.OwnerResponseAt, r.RecheckAt, r.RestateAt} {
				if responseAt.After(at) {
					at = responseAt
				}
			}
		}
	}
	return at
}

// staleTodoUnplannedReason applies the deterministic exclusions that do not require extra stores. now distinguishes
// a future/unclaimed reminder from one already pushed; open owner asks and queues are checked by the caller.
func staleTodoUnplannedReason(t Todo, now time.Time) staleTodoSkip {
	if t.DoneAt != nil || t.Cancelled() || t.closedForGood() {
		return staleSkipClosed
	}
	if isAskTodo(t.ID) || t.isConcern() {
		if isAskTodo(t.ID) {
			return staleSkipAsk
		}
		return staleSkipConcern
	}
	if t.ItemType == db.ItemTypePersonal {
		return staleSkipPersonal
	}
	if t.SomedayUntil != nil {
		// Any recorded someday placement leaves the active stale queue. The existing lifecycle/restore path brings
		// an elapsed dated someday back when it is due; this scanner must not race that transition.
		return staleSkipSomeday
	}
	if todoHasActiveAgent(t) {
		return staleSkipAgent
	}
	// Use the effective review state and the latest verdict, not execution_state. A stale projection can still say
	// running after task_review raised needs_user; the review/waits ledgers are authoritative for this decision.
	if v := t.Supervision; v != nil {
		switch v.state(t) {
		case reviewPending, reviewParked, reviewNeedsUser, reviewUserCheck, reviewTimedOut, reviewClosing:
			// These states have an existing reviewer/owner/park/timeout path. reviewRework and ordinary "" mean the
			// work should continue; with no Agent or next check they are exactly the stale case.
			return staleSkipReview
		}
		if r := triageLatestReview(v); r != nil && r.Verdict == reviewNeedsUser && !ownerDecisionReturned(v) {
			return staleSkipReview
		}
		if v.Waits != nil {
			return staleSkipReview
		}
	}
	if t.WaitingKind != "" {
		// All three structured kinds are treated as a wait. owner_decision/owner_action and external have their own
		// reminder/review paths; an empty WaitingOn is invalid for new writes but legacy rows still suppress safely.
		return staleSkipWaitingKind
	}
	if len(t.After) > 0 {
		// The request-prerequisite graph and todo_ready wake own these to-dos in the first version, both while a
		// prerequisite is unresolved and after it becomes satisfied. Taking over from an old ready wake is a later
		// escalation; this avoids duplicate supervision for the same dependency transition.
		return staleSkipPrerequisite
	}
	if t.planPending {
		return staleSkipReview // a live plan-approval card is a concrete next action
	}
	if t.StartError != "" {
		return staleSkipReview // the failed-start/remedy path already owns this to-do
	}
	if t.RemindAt != nil && t.RemindAt.After(now) {
		// Only a future reminder is a next check. A past reminder, whether claimed or not, is not future work; if the
		// reminder loop failed or the reminder was already pushed, stale supervision may still review the to-do.
		return staleSkipReminder
	}
	if t.Responsible != nil {
		return staleSkipResponsible
	}
	if t.WaitState != nil {
		// A reported runtime wait (user/external/dependency/date) is a structured next-step claim. This first version
		// suppresses on its presence rather than proving that its target has a live subscription/wake; validating
		// wake credibility is follow-up work. Natural-language "wait for X" in Notes is deliberately not parsed and
		// remains reportable. The existing runtime-block supervision handles stalled rechecks.
		return staleSkipRuntimeWait
	}
	return ""
}

// staleTodoCandidate is the pure age decision after all I/O-backed exclusions (open decisions/cards, dependencies,
// queues) have been checked.
func staleTodoCandidate(t Todo, now time.Time, threshold time.Duration) (key string, minutes int, ok bool) {
	if !staleTodoOlderThan(t, now, threshold) {
		return "", 0, false
	}
	baseline := staleTodoBaseline(t)
	// The key names one stagnation phase by its last real change. A new edit, review, link or restoration changes the
	// key; the same old key across scans, restarts and managers is acknowledged once by supervision_dedup.
	return "unplanned@" + baseline.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano), int(now.Sub(baseline).Minutes()), true
}

// staleTodoOlderThan applies the deterministic exclusions and a caller-specific age threshold.
func staleTodoOlderThan(t Todo, now time.Time, threshold time.Duration) bool {
	if reason := staleTodoUnplannedReason(t, now); reason != "" {
		return false
	}
	baseline := staleTodoBaseline(t)
	return !baseline.IsZero() && now.Sub(baseline) >= threshold
}
