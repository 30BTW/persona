package directionwake

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Held-decision wait policy (#4930, decision_wait.go). These are pure rules over the facts the
// root acceptance ledger holds; the root Service keeps the store and delivery.
const (
	// WaitDeadline: a decision is held only when a briefing is due at least this long before
	// its deadline, so one whose deadline is nearer when raised is always pushed.
	WaitDeadline = 12 * time.Hour
	// WaitNotice: how long the owner has from the push of a held decision until something else happens to it. One no
	// briefing brought to them is pushed once its deadline is this near (an hour after the latest briefing it could
	// count on), and none goes back to its supervisor sooner after it was put to them (WithOwner).
	WaitNotice = 11 * time.Hour
	// WaitFor: a decision is held only when a briefing is due within this long, and one the owner
	// has not answered this long after it was raised is pushed, with a briefing on or not.
	WaitFor = 24 * time.Hour
	// FallbackAfter: with no facts briefing on, a held decision is told to main once after this
	// long (#33596 B), still without a phone push.
	FallbackAfter = 2 * time.Hour
	// RaiseAgainAfter: a decision sent back to its supervisor for its age is the owner's again when the supervisor
	// neither raised it anew nor ended it for this long. This and RemindEvery are defaults to tune here, nowhere else.
	RaiseAgainAfter = 24 * time.Hour
	// RemindEvery: a decision that is the owner's again is pushed once, then at most once in this long until answered.
	RemindEvery = 3 * 24 * time.Hour
	// RemindGap: two decisions that are the owner's again are not pushed closer together than this, so that however
	// many came back at once, the phone rings for them three times a day at most.
	RemindGap = 8 * time.Hour
)

// Why a can_wait decision is pushed all the same, in the words task_review answers with.
const (
	NoWaitNeverDefault = "it cannot be undone or other people will see it"
	NoWaitGrant        = "its deadline only reminds the user: only their own press grants execution"
	NoWaitDeadline     = "its deadline is within 12 hours"
	NoWaitBriefingSoon = "no daily briefing is due within 24 hours"
	NoWaitBriefingTime = "no daily briefing is due at least 12 hours before its deadline"
	NoWaitBriefingDay  = "no daily briefing is due at least 12 hours before it goes back to you after a day"
	NotKept            = "it could not be kept as held"
)

// DecisionFacts is the subset of the acceptance ask the wait policy reads. Fields are unexported so
// the package adds no exported-field record to the domain ratchet; the root builds it through
// NewDecisionFacts, and the package's own tests read the fields directly.
type DecisionFacts struct {
	deadline    time.Time
	dueAt       time.Time
	askedAt     time.Time
	acceptedAt  time.Time
	mainToldAt  time.Time
	agentReply  bool
	forBriefing bool
}

// NewDecisionFacts builds the wait-policy view of an acceptance ask.
func NewDecisionFacts(askedAt, deadline, dueAt, acceptedAt, mainToldAt time.Time, agentReply, forBriefing bool) DecisionFacts {
	return DecisionFacts{
		deadline: deadline, dueAt: dueAt, askedAt: askedAt, acceptedAt: acceptedAt,
		mainToldAt: mainToldAt, agentReply: agentReply, forBriefing: forBriefing,
	}
}

// HeldForBriefing reports whether a decision is still held for a briefing: a decide ask raised with
// can_wait, not yet answered and without an agent reply, since it was asked.
func HeldForBriefing(d DecisionFacts) bool {
	return d.forBriefing && !d.askedAt.IsZero() && d.acceptedAt.IsZero() && !d.agentReply
}

// CannotUndo reports a decision that cannot be undone or that other people will see: the why-only
// fact (neverDefaultWhy, from the owner-decision wording) or taking its recommendation at the
// deadline could not be undone.
func CannotUndo(deadline time.Time, reversible, neverDefaultWhy bool) bool {
	return neverDefaultWhy || !deadline.IsZero() && !reversible
}

// Waits says whether a can_wait decision is held for the briefing when raised at now. briefingDue
// is when the next facts briefing runs (zero: none). It returns the reason it is not held, in the
// words task_review answers with.
func Waits(deadline time.Time, reversible, neverDefaultWhy bool, briefingDue, now time.Time) (bool, string) {
	switch {
	case CannotUndo(deadline, reversible, neverDefaultWhy):
		return false, NoWaitNeverDefault
	case !deadline.IsZero() && deadline.Sub(now) < WaitDeadline:
		return false, NoWaitDeadline
	}
	switch due := briefingDue; {
	case due.IsZero():
		return true, "" // no briefing at all: Needs you, and a push only after a day (WaitOver)
	case due.Sub(now) > WaitFor:
		return false, NoWaitBriefingSoon
	case !deadline.IsZero() && due.After(deadline.Add(-WaitDeadline)):
		return false, NoWaitBriefingTime
	}
	return true, ""
}

// NoWaitReason is reason (Waits) for a decision whose recommendation only the owner's press can grant (grants) and that
// is not irreversible or visible to others besides: its own deadline does not keep it from waiting because it cannot be
// undone, but because it only reminds. Without a deadline its why_owner is what keeps it from waiting. One the owner
// keeps waiting (assistant.direction_decisions_wait) was held to the ordinary 24 hours but has no deadline to name.
func NoWaitReason(reason string, deadline time.Time, grants bool) string {
	switch {
	case grants && !deadline.IsZero() && reason == NoWaitNeverDefault:
		return NoWaitGrant
	case deadline.IsZero() && reason == NoWaitBriefingTime:
		return NoWaitBriefingDay
	}
	return reason
}

// WaitOver says why a decision held for a briefing since it was raised is pushed after all at now ("": it still waits).
// briefed: a daily briefing with facts is on. With none on it is in Needs you without a push for WaitFor; past that it
// would go back to its supervisor and leave Needs you, so it is pushed first. One without a deadline has no default
// that would answer it: going back is its deadline, and its push comes as early as one with the ordinary 24 hours.
func WaitOver(d DecisionFacts, briefed bool, now time.Time) string {
	switch {
	case now.Sub(d.askedAt) >= WaitFor:
		return "the owner did not answer it within 24 hours"
	case !briefed:
		return ""
	case d.deadline.IsZero() && now.Sub(d.askedAt) >= WaitFor-WaitNotice:
		return "no briefing brought it to the owner within 13 hours and nothing is taken for them"
	case !d.deadline.IsZero() && d.dueAt.IsZero() && !now.Before(d.deadline.Add(-WaitNotice)):
		return "no briefing brought it to the owner and its deadline is within 11 hours"
	}
	return ""
}

// RaiseAgain says a decision its supervisor has had back since returnedAt (zero: it was not sent back) is the owner's
// again at now, though its facts were not confirmed: nobody else is going to bring it up. An Agent of the task that went
// on may have settled the question: while one works it does not come back, and the day starts anew at turnEnd, the end
// of the last turn (zero: none known). It comes back after RemindEvery in any case, so that an Agent that never rests
// does not keep the question from the owner.
func RaiseAgain(returnedAt, turnEnd time.Time, working bool, now time.Time) bool {
	switch waited := now.Sub(returnedAt); {
	case returnedAt.IsZero() || waited < RaiseAgainAfter:
		return false
	case waited >= RemindEvery:
		return true
	}
	return !working && now.Sub(turnEnd) >= RaiseAgainAfter
}

// PushOrder sorts the decisions ids for their pushes: the one least recently pushed (putAt; zero: never) first, so that
// with RemindGap between two of them each gets its turn.
func PushOrder(ids []string, putAt func(id string) time.Time) {
	slices.SortFunc(ids, func(a, b string) int { return cmp.Or(putAt(a).Compare(putAt(b)), strings.Compare(a, b)) })
}

// PutOff says the owner put the decision's task off until a time after now (nil: they did not): a decision neither
// comes back nor is pushed again meanwhile.
func PutOff(until *time.Time, now time.Time) bool { return until != nil && until.After(now) }

// RemindDue says why a decision that is the owner's again since raisedAt (zero: it is not) is pushed at now ("": it is
// not due). putAt is its last push that went out, last the last one of any such decision.
func RemindDue(raisedAt, putAt, last, now time.Time) string {
	switch {
	case raisedAt.IsZero() || !last.IsZero() && now.Sub(last) < RemindGap:
		return ""
	case putAt.Before(raisedAt):
		return "its supervisor had it back for a day and did not raise it again"
	case now.Sub(putAt) >= RemindEvery:
		return "the owner has not answered it for 3 days"
	}
	return ""
}

// WithOwner says a decision that waited for a briefing is not to go back to its supervisor yet, however old it is:
// nothing put it to the owner so far, or the push or the briefing that did (at putAt; zero: neither) was less than
// WaitNotice ago.
func WithOwner(d DecisionFacts, putAt, now time.Time) bool {
	return HeldForBriefing(d) || !putAt.IsZero() && now.Sub(putAt) < WaitNotice
}
