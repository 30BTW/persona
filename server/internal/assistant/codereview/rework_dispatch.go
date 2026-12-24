package codereview

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func beginDispatch(d *assistantwire.ReworkDispatch, now time.Time, reviewID string, reviewRound, seq int, token, machine, session string) {
	*d = assistantwire.ReworkDispatch{
		PendingAt: now, PendingSession: session, PendingMachine: machine,
		ReviewID: assistantwire.AutoReviewID(reviewID), ReviewRound: reviewRound, AttemptSeq: seq, AttemptToken: token,
	}
}

// ReworkDispatchPending reports whether a rework delivery attempt is waiting for its receipt.
func ReworkDispatchPending(d assistantwire.ReworkDispatch) bool { return !d.PendingAt.IsZero() }

// BeginReworkDispatch starts a new auto-review rework delivery attempt bound to the exact review run/round and the
// non-empty target chosen before the send. It refuses when an attempt or confirmed dispatch is already in flight.
func BeginReworkDispatch(r *assistantwire.ReworkState, now time.Time, reviewID string, reviewRound int, token, machine, session string) bool {
	if r == nil || now.IsZero() || token == "" || machine == "" || session == "" {
		return false
	}
	if !r.ReworkDispatchedAt.IsZero() || !r.ReworkDispatch.PendingAt.IsZero() {
		return false
	}
	r.ReworkAttemptSeq++
	beginDispatch(&r.ReworkDispatch, now, reviewID, reviewRound, r.ReworkAttemptSeq, token, machine, session)
	return true
}

// BeginManualReworkDispatch resets a previous unconfirmed attempt and starts a bound manual rework attempt once the
// concrete target is known. A confirmed new round (ReworkStartedAt set) is never replaced.
func BeginManualReworkDispatch(r *assistantwire.ReworkState, now time.Time, reviewID string, reviewRound int, token, machine, session string) bool {
	if r == nil || !r.ReworkStartedAt.IsZero() {
		return false
	}
	r.ReworkDispatch = assistantwire.ReworkDispatch{}
	r.ReworkDispatchedAt = time.Time{}
	r.ReworkTargetSession, r.ReworkTargetMachine = "", ""
	return BeginReworkDispatch(r, now, reviewID, reviewRound, token, machine, session)
}

// ResetReworkAttempt drops any in-flight attempt and confirmed target without touching ReworkStartedAt.
func ResetReworkAttempt(r *assistantwire.ReworkState) {
	if r == nil {
		return
	}
	r.ReworkDispatch = assistantwire.ReworkDispatch{}
	r.ReworkDispatchedAt = time.Time{}
	r.ReworkTargetSession, r.ReworkTargetMachine = "", ""
}

// CancelReworkDispatch drops an in-flight attempt after a failed send.
func CancelReworkDispatch(r *assistantwire.ReworkState) bool {
	if r.ReworkDispatch.PendingAt.IsZero() {
		return false
	}
	r.ReworkDispatch = assistantwire.ReworkDispatch{}
	return true
}

// CancelReworkDispatchAttempt clears the pending attempt only when its full binding matches the failing attempt.
// A failure before the target was chosen (empty identity) or a stale attempt's failure never cancels a newer pending.
func CancelReworkDispatchAttempt(r *assistantwire.ReworkState, token, reviewID string, reviewRound int, machine, session string) bool {
	d := r.ReworkDispatch
	if d.PendingAt.IsZero() || machine == "" || session == "" {
		return false
	}
	if d.PendingMachine != machine || d.PendingSession != session {
		return false
	}
	if d.AttemptToken != "" {
		if token != d.AttemptToken || d.ReviewID != assistantwire.AutoReviewID(reviewID) || d.ReviewRound != reviewRound {
			return false
		}
	}
	r.ReworkDispatch = assistantwire.ReworkDispatch{}
	return true
}

// ConfirmReworkDispatch records the delivery receipt only when it matches the active attempt's full binding
// (token, review run/round and exact target machine/session). An old attempt's late receipt carries its own token
// and is ignored. It joins an early turn only when that turn came from the same target and not before the attempt.
// Stored attempts from before the binding fields existed keep the legacy empty-token/identity compatibility.
func ConfirmReworkDispatch(r *assistantwire.ReworkState, now time.Time, token, reviewID string, reviewRound int, machine, session string) bool {
	d := r.ReworkDispatch
	if d.PendingAt.IsZero() || machine == "" || session == "" {
		return false
	}
	newStyle := d.AttemptToken != ""
	if newStyle {
		// New-style binding: compare round strictly, including round 0, so round 0 and round 1 never alias.
		if token != d.AttemptToken || d.ReviewID != assistantwire.AutoReviewID(reviewID) || reviewRound != d.ReviewRound {
			return false
		}
	} else {
		// Legacy pending written before attempt binding existed: retain wildcard compatibility.
		if d.ReviewID != "" && d.ReviewID != assistantwire.AutoReviewID(reviewID) {
			return false
		}
		if d.ReviewRound != 0 && reviewRound != d.ReviewRound {
			return false
		}
	}
	if d.PendingMachine != machine || d.PendingSession != session {
		return false
	}
	r.ReworkDispatchedAt = now
	r.ReworkTargetSession, r.ReworkTargetMachine = session, machine
	if !d.TurnSeenAt.IsZero() && d.TurnMachine == machine && d.TurnSession == session && !d.TurnSeenAt.Before(d.PendingAt) {
		r.ReworkStartedAt = d.TurnSeenAt
	}
	r.ReworkDispatch = assistantwire.ReworkDispatch{}
	return true
}

// ObservePendingReworkTurn records an early turn from the pending attempt's exact target. It never stamps the new
// round before the receipt joins it.
func ObservePendingReworkTurn(r *assistantwire.ReworkState, now time.Time, machine, session string) bool {
	d := r.ReworkDispatch
	if d.PendingAt.IsZero() || !d.MatchesTarget(machine, session) || now.Before(d.PendingAt) {
		return false
	}
	if d.TurnSeenAt.IsZero() {
		d.TurnSeenAt = now
		d.TurnMachine, d.TurnSession = machine, session
	}
	r.ReworkDispatch = d
	return true
}

// ObserveConfirmedReworkTurn stamps the new work round for a turn from the confirmed dispatch target. The target is
// exact, so a replacement worker B unlocks even when the original reviewed worker was A.
func ObserveConfirmedReworkTurn(r *assistantwire.ReworkState, now time.Time, machine, session string) bool {
	targetMachine, targetSession, since, ok := r.ConfirmedTarget()
	if !ok || targetMachine != machine || targetSession != session || now.Before(since) {
		return false
	}
	if r.ReworkStartedAt.IsZero() {
		r.ReworkStartedAt = now
	}
	return true
}

// BindEscalatedReworkTarget binds a successful ladder/handoff candidate as the confirmed rework target. The handoff
// already accepted delivery, so no receipt is pending; the next matching worker turn confirms the new round. A newer
// in-flight attempt is left untouched.
func BindEscalatedReworkTarget(r *assistantwire.ReworkState, now time.Time, machine, session string) bool {
	if r == nil || machine == "" || session == "" || !r.ReworkDispatch.PendingAt.IsZero() {
		return false
	}
	r.ReworkDispatch = assistantwire.ReworkDispatch{}
	r.ReworkDispatchedAt = now
	r.ReworkTargetMachine, r.ReworkTargetSession = machine, session
	return true
}

// BindCurrentEscalatedReworkTarget applies BindEscalatedReworkTarget only to a current-round blocking/failed review
// whose new work round is not yet confirmed; a generic handoff must not retarget a clean/running/old review.
func BindCurrentEscalatedReworkTarget(r *assistantwire.ReworkState, now time.Time, machine, session string, reviewRound, taskRound int, startedAt time.Time, state string) bool {
	if !startedAt.IsZero() || taskRound <= reviewRound ||
		(state != string(assistantwire.AutoReviewRunStateBlocking) && state != string(assistantwire.AutoReviewRunStateFailed)) {
		return false
	}
	ResetReworkAttempt(r)
	return BindEscalatedReworkTarget(r, now, machine, session)
}

// BeginEscalationWatch arms the early-turn cache before launching a replacement candidate. It does not clear the
// current pending attempt; the later fresh bind decides whether the handoff supersedes it.
func BeginEscalationWatch(r *assistantwire.ReworkState, now time.Time, reviewID string, reviewRound int, priorToken string) {
	if r == nil {
		return
	}
	r.Escalation = &assistantwire.EscalationWatch{
		StartedAt: now.UTC(), ReviewID: assistantwire.AutoReviewID(reviewID), ReviewRound: reviewRound, PriorToken: priorToken,
	}
}

// ObserveEscalationTurn caches the first eligible worker turn observed while a handoff is in flight. The exact
// source is stored so the bind can join only the matching new candidate.
func ObserveEscalationTurn(r *assistantwire.ReworkState, now time.Time, machine, session string) bool {
	w := r.Escalation
	if w == nil || machine == "" || session == "" || !w.TurnSeenAt.IsZero() {
		return false
	}
	w.TurnMachine, w.TurnSession, w.TurnSeenAt = machine, session, now.UTC()
	return true
}

// BindFreshEscalatedTarget validates that the handoff still targets the same review round and was not superseded by
// a newer rework attempt. A stale handoff returns false WITHOUT resetting any pending state. A fresh handoff binds
// the new confirmed target and immediately joins a cached first turn from that exact target.
func BindFreshEscalatedTarget(r *assistantwire.ReworkState, now time.Time, machine, session, reviewID string, reviewRound int) bool {
	w := r.Escalation
	if w == nil || machine == "" || session == "" {
		return false
	}
	if w.ReviewID != assistantwire.AutoReviewID(reviewID) || w.ReviewRound != reviewRound {
		return false
	}
	// A different pending attempt registered after the watch was armed supersedes this handoff. This includes the
	// case where the watch was armed with no prior token: any pending attempt appearing in the window is newer.
	if d := r.ReworkDispatch; !d.PendingAt.IsZero() && d.AttemptToken != w.PriorToken {
		return false
	}
	cached := !w.TurnSeenAt.IsZero() && w.TurnMachine == machine && w.TurnSession == session && !w.TurnSeenAt.Before(w.StartedAt)
	startedAt := w.TurnSeenAt
	r.Escalation = nil
	ResetReworkAttempt(r)
	r.ReworkDispatchedAt = now.UTC()
	r.ReworkTargetMachine, r.ReworkTargetSession = machine, session
	if cached {
		r.ReworkStartedAt = startedAt
	}
	return true
}

// ClearEscalationWatch discards a stale/finished watch without touching the pending attempt or confirmed target.
func ClearEscalationWatch(r *assistantwire.ReworkState) {
	if r != nil {
		r.Escalation = nil
	}
}

type reworkTargetBoundKey struct{}

// WithReworkTargetBound carries a callback invoked once the concrete send target (machine, session) is selected,
// before the send and before any early turn can be observed. It lets callers register a target-bound pending
// attempt instead of an empty-target one. A non-nil error aborts the send so a failed registration never proceeds.
func WithReworkTargetBound(ctx context.Context, fn func(context.Context, string, string) error) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, reworkTargetBoundKey{}, fn)
}

// NotifyReworkTargetBound invokes the target-bound callback when present and returns its error.
func NotifyReworkTargetBound(ctx context.Context, machine, session string) error {
	if fn, _ := ctx.Value(reworkTargetBoundKey{}).(func(context.Context, string, string) error); fn != nil {
		return fn(ctx, machine, session)
	}
	return nil
}

type reworkSendFailedKey struct{}

// WithReworkSendFailed carries a callback for an asynchronous (offline/resume) send failure that the synchronous
// caller cannot observe, so the rework attempt can be conditionally cleaned up.
func WithReworkSendFailed(ctx context.Context, fn func(context.Context, proto.Session, error)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, reworkSendFailedKey{}, fn)
}

// NotifyReworkSendFailed invokes the async send-failure callback when present.
func NotifyReworkSendFailed(ctx context.Context, c proto.Session, err error) {
	if fn, _ := ctx.Value(reworkSendFailedKey{}).(func(context.Context, proto.Session, error)); fn != nil {
		fn(ctx, c, err)
	}
}

type reworkDeliveredKey struct{}

// WorkerTurn is the eligibility view of one task agent for a rework turn check. Fields stay unexported so the
// application package does not add an exported-field record; callers build it through NewWorkerTurn.
type WorkerTurn struct {
	machineID  string
	sessionID  string
	source     string
	startError string
	released   bool
	dismissed  bool
	readOnly   bool
}

// NewWorkerTurn builds a WorkerTurn eligibility view.
func NewWorkerTurn(machineID, sessionID, source, startError string, released, dismissed, readOnly bool) WorkerTurn {
	return WorkerTurn{
		machineID: machineID, sessionID: sessionID, source: source, startError: startError,
		released: released, dismissed: dismissed, readOnly: readOnly,
	}
}

// IsActiveReworkWorker reports whether source (machine, session) is an active, non-review, readable worker in the
// supplied agent views. The exact dispatch tuple is checked separately; this only classifies the binding.
// sameMachine resolves machine aliases (the root supplies Service.sameMachine).
func IsActiveReworkWorker(machine, session, reviewerMachine, reviewerSession string, sameMachine func(string) bool, workers []WorkerTurn) bool {
	if machine == "" || session == "" {
		return false
	}
	if reviewerSession != "" && session == reviewerSession && sameMachine(reviewerMachine) {
		return false
	}
	for _, w := range workers {
		if w.released || w.dismissed || w.source == "review" || w.startError != "" || w.sessionID == "" {
			continue
		}
		if w.sessionID != session || !sameMachine(w.machineID) || w.readOnly {
			continue
		}
		return true
	}
	return false
}

// ApplyReworkTurn records or confirms a worker turn against the rework state. It owns the pending-vs-confirmed
// transition so the root service only supplies the source and the already-classified worker eligibility.
func ApplyReworkTurn(r *assistantwire.ReworkState, now time.Time, machine, session string, workerEligible bool) bool {
	if !workerEligible {
		return false
	}
	if r.ReworkDispatch.PendingAt.IsZero() {
		return ObserveConfirmedReworkTurn(r, now, machine, session)
	}
	if r.ReworkDispatch.MatchesTarget(machine, session) {
		return ObservePendingReworkTurn(r, now, machine, session)
	}
	return false
}

// WithReworkDelivered carries a callback invoked once the node accepts a rework send, before
// any feed write, so delivery confirmation does not depend on the feed write succeeding.
func WithReworkDelivered(ctx context.Context, fn func(context.Context, proto.Session)) context.Context {
	return context.WithValue(ctx, reworkDeliveredKey{}, fn)
}

// NotifyReworkDelivered invokes the context's rework delivery callback when present.
func NotifyReworkDelivered(ctx context.Context, c proto.Session) {
	if fn, _ := ctx.Value(reworkDeliveredKey{}).(func(context.Context, proto.Session)); fn != nil {
		fn(ctx, c)
	}
}

// ErrText renders an error for a review failure reason, or "the node made none" for nil.
func ErrText(err error) string {
	if err == nil {
		return "the node made none"
	}
	return err.Error()
}

type turnStartSourceKey struct{}

// WithTurnStartSource tags ctx with the session whose turn start triggered this work.
func WithTurnStartSource(ctx context.Context, machine, session string) context.Context {
	if machine == "" || session == "" {
		return ctx
	}
	return context.WithValue(ctx, turnStartSourceKey{}, [2]string{machine, session})
}

// TurnStartSourceFrom returns the session tagged by WithTurnStartSource, or two empty strings.
func TurnStartSourceFrom(ctx context.Context) (string, string) {
	src, _ := ctx.Value(turnStartSourceKey{}).([2]string)
	return src[0], src[1]
}
