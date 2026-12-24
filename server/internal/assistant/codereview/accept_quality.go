package codereview

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// AcceptDisposition is the structured disposition a caller gives task_review(accepted): the
// conclusion outcome, owner verification, linked follow-up deferral, covered-by carrier, a
// caller-verified owner decision, or an explicit structured auto-review waiver. Ordinary
// conclusion reason text is not a disposition. Fields stay unexported and are built through
// NewAcceptDisposition.
type AcceptDisposition struct {
	outcome               string
	followUpID            string
	deferredScope         string
	followUpTitle         string
	followUpNotes         string
	followUpCriteria      []string
	coveredByID           string
	coveredByTitle        string
	coveredByNotes        string
	coveredByCriteria     []string
	verifiedOwnerDecision string
	waiverReason          string
	userCheck             bool
	targetBound           bool
	targetReviewID        assistantwire.AutoReviewID
	targetReviewRound     int
	targetTaskRound       int
}

// NewAcceptDisposition builds the structured disposition checked against independent auto-review state.
// verifiedOwnerDecision must be an owner decision the caller already verified for this task and review; pass "" otherwise.
func NewAcceptDisposition(outcome, followUpID, deferredScope, coveredByID, verifiedOwnerDecision, waiverReason string, userCheck bool) AcceptDisposition {
	return AcceptDisposition{
		outcome:               strings.TrimSpace(outcome),
		followUpID:            strings.TrimSpace(followUpID),
		deferredScope:         strings.TrimSpace(deferredScope),
		coveredByID:           strings.TrimSpace(coveredByID),
		verifiedOwnerDecision: strings.TrimSpace(verifiedOwnerDecision),
		waiverReason:          strings.TrimSpace(waiverReason),
		userCheck:             userCheck,
	}
}

// WithReviewTarget binds the disposition to the independent auto-review run and rounds observed at pre-check.
func (d AcceptDisposition) WithReviewTarget(reviewID assistantwire.AutoReviewID, reviewRound, taskRound int) AcceptDisposition {
	d.targetBound, d.targetReviewID, d.targetReviewRound, d.targetTaskRound = true, reviewID, reviewRound, taskRound
	return d
}

// WithFollowUp attaches the linked follow-up's latest text so a blocking/failed review disposition is
// checked against the review's findings at the write boundary.
func (d AcceptDisposition) WithFollowUp(title, notes string, criteria ...string) AcceptDisposition {
	d.followUpTitle, d.followUpNotes, d.followUpCriteria = title, notes, append([]string(nil), criteria...)
	return d
}

// WithCoveredBy attaches the covered-by task's latest text so a blocking/failed review disposition is
// checked against the review's findings at the write boundary.
func (d AcceptDisposition) WithCoveredBy(title, notes string, criteria ...string) AcceptDisposition {
	d.coveredByTitle, d.coveredByNotes, d.coveredByCriteria = title, notes, append([]string(nil), criteria...)
	return d
}

func (d AcceptDisposition) cannot() bool { return d.outcome == "cannot" }

func (d AcceptDisposition) linkedFollowUp() bool { return d.followUpID != "" && d.deferredScope != "" }

func (d AcceptDisposition) ownerOverride() bool { return d.userCheck || d.verifiedOwnerDecision != "" }

func (d AcceptDisposition) structuredDisposition() bool {
	return d.cannot() || d.userCheck || d.linkedFollowUp() || d.coveredByID != "" ||
		d.verifiedOwnerDecision != "" || d.waiverReason != ""
}

// Kind names the structured disposition used to accept past an active auto-review gate.
func (d AcceptDisposition) Kind() string {
	switch {
	case d.cannot():
		return "cannot"
	case d.userCheck:
		return "user_check"
	case d.linkedFollowUp():
		return "linked_follow_up"
	case d.coveredByID != "":
		return "covered_by"
	case d.verifiedOwnerDecision != "":
		return "owner_decision"
	case d.waiverReason != "":
		return "auto_review_waiver"
	}
	return ""
}

// WaiverReason is the explicit structured auto-review waiver rationale, empty when none was given.
func (d AcceptDisposition) WaiverReason() string { return d.waiverReason }

// OwnerDecisionID is the caller-verified owner decision authorizing acceptance, empty when none was given.
func (d AcceptDisposition) OwnerDecisionID() string { return d.verifiedOwnerDecision }

// TargetReviewID is the independent auto-review id the disposition was verified against, empty when unbound.
func (d AcceptDisposition) TargetReviewID() assistantwire.AutoReviewID {
	if !d.targetBound {
		return ""
	}
	return d.targetReviewID
}

// TargetTaskRound is the task round the disposition was verified against, zero when unbound.
func (d AcceptDisposition) TargetTaskRound() int {
	if !d.targetBound {
		return 0
	}
	return d.targetTaskRound
}

// NormalizeAutoReviewWaiver trims and validates the structured auto-review waiver argument.
func NormalizeAutoReviewWaiver(verdict string, w *assistantwire.AutoReviewWaiver) error {
	if w == nil {
		return nil
	}
	reason := strings.TrimSpace(w.Reason)
	if len([]rune(reason)) > 600 {
		reason = string([]rune(reason)[:600])
	}
	w.Reason = reason
	if verdict != "accepted" || w.Reason == "" {
		return fmt.Errorf("auto_review_waiver requires verdict=accepted and a non-empty reason")
	}
	return nil
}

// WaiverReason returns the waiver's trimmed reason, or "" when no waiver was given.
func WaiverReason(w *assistantwire.AutoReviewWaiver) string {
	if w == nil {
		return ""
	}
	return w.Reason
}

// AcceptDispositionRecord returns the persisted audit record when the acceptance gate applied,
// nil when no running/blocking/failed auto-review needed an explicit disposition.
func AcceptDispositionRecord(in assistantwire.AutoReviewViewInput, reviewRound, currentRound int, d AcceptDisposition) *assistantwire.AutoReviewDisposition {
	if !AcceptQualityGateApplies(in, reviewRound, currentRound) {
		return nil
	}
	return &assistantwire.AutoReviewDisposition{
		Kind: d.Kind(), Reason: d.WaiverReason(), OwnerDecisionID: assistantwire.OwnerDecisionID(d.OwnerDecisionID()),
		FollowUpTodoID: wireids.TodoID(d.followUpID), CoveredByTodoID: wireids.TodoID(d.coveredByID),
		ReviewID: in.ReviewID, ReviewState: string(in.RunState), ReviewOutcome: string(in.Outcome),
		ReviewRound: reviewRound, TaskRound: currentRound,
	}
}

func acceptReviewBlocking(in assistantwire.AutoReviewViewInput) bool {
	return in.RunState == assistantwire.AutoReviewRunStateBlocking ||
		in.Outcome == assistantwire.AutoReviewOutcomeBlocking ||
		in.Outcome == assistantwire.AutoReviewOutcomeReworkCapReached
}

func acceptReviewFailed(in assistantwire.AutoReviewViewInput) bool {
	if IsDisabledDegradation(in.FailureText) || in.FailureText == WhyNoChange {
		return false
	}
	switch in.Outcome {
	case assistantwire.AutoReviewOutcomeFailed, assistantwire.AutoReviewOutcomeTimedOut,
		assistantwire.AutoReviewOutcomeBudgetExceeded, assistantwire.AutoReviewOutcomePermissionBlocked,
		assistantwire.AutoReviewOutcomeUnavailable:
		return true
	}
	return in.RunState == assistantwire.AutoReviewRunStateFailed
}

func acceptReviewStale(in assistantwire.AutoReviewViewInput, reviewRound, currentRound int) bool {
	return reviewRound != currentRound && !in.ReworkStartedAt.IsZero()
}

// AcceptQualityGateApplies reports whether accepting now is subject to the independent
// auto-review disposition requirement: a started run is still running, or a current-round
// blocking/failed run was not superseded by a confirmed new work round.
func AcceptQualityGateApplies(in assistantwire.AutoReviewViewInput, reviewRound, currentRound int) bool {
	if in.RunState == "" && in.Outcome == "" {
		return false
	}
	if in.RunState == assistantwire.AutoReviewRunStateRunning {
		// Only a started running review is gated; terminal states are judged without StartedAt.
		return !in.StartedAt.IsZero()
	}
	return !acceptReviewStale(in, reviewRound, currentRound) && (acceptReviewBlocking(in) || acceptReviewFailed(in))
}

func (d AcceptDisposition) reviewTargetChanged(in assistantwire.AutoReviewViewInput, reviewRound, currentRound int) bool {
	if !d.targetBound {
		return false
	}
	return d.targetReviewID != in.ReviewID || d.targetReviewRound != reviewRound || d.targetTaskRound != currentRound
}

func reviewDispositionCoverage(in assistantwire.AutoReviewViewInput, d AcceptDisposition) error {
	if d.cannot() || d.userCheck || d.verifiedOwnerDecision != "" || d.waiverReason != "" {
		return nil
	}
	// Text coverage only proves the visible head/tail statements match. When the persisted findings lost middle
	// content to bounded clipping, an intermediate blocking finding could be hidden; fail closed and require
	// rework, owner verification/decision, or an explicit waiver instead of a follow-up/covered_by text match.
	if FindingsTextTruncated(in.FindingsTruncated, in.Findings) {
		return fmt.Errorf("cannot accept task %s: the independent auto-review findings were truncated to a bounded preview, so text coverage cannot prove every finding was handled; send the review back with rework, use user_check or a verified owner decision, or record an explicit auto_review_waiver", in.TodoID)
	}
	if d.linkedFollowUp() {
		if !acceptgap.ReviewCovered(d.deferredScope, d.followUpID, d.followUpTitle, d.followUpNotes, d.followUpCriteria, in.Findings, in.FailureText) {
			return fmt.Errorf("cannot accept task %s: linked follow-up %s and deferred_scope do not cover the independent auto-review findings: name the review findings in the follow-up and deferred_scope, or use user_check, a verified owner decision, or an explicit auto_review_waiver", in.TodoID, d.followUpID)
		}
		return nil
	}
	if d.coveredByID != "" && !acceptgap.ReviewCovered("", d.coveredByID, d.coveredByTitle, d.coveredByNotes, d.coveredByCriteria, in.Findings, in.FailureText) {
		return fmt.Errorf("cannot accept task %s: covered_by_todo_id %s does not cover the independent auto-review findings: name the task carrying the review findings, or use user_check, a verified owner decision, or an explicit auto_review_waiver", in.TodoID, d.coveredByID)
	}
	return nil
}

// AcceptQualityRefusal refuses a bare task_review(accepted) that would silently close or cancel
// a started running independent auto-review (StartedAt non-zero), or silently accept a
// current-round blocking or failed auto-review without an explicit structured disposition.
// Disabled, clean, skipped, cancelled, cannot and rework paths pass. A blocking/failed review
// is old only when a confirmed new work round started after it (ReworkStartedAt set), not
// merely because the ledger round was bumped before the rework was sent or when sending failed.
func AcceptQualityRefusal(in assistantwire.AutoReviewViewInput, reviewRound, currentRound int, d AcceptDisposition, fallbackTimeout time.Duration) error {
	if d.reviewTargetChanged(in, reviewRound, currentRound) {
		return fmt.Errorf(
			"the independent auto-review for task %s changed while accepting (expected %s round %d/%d, found %s round %d/%d): nothing was written, retry task_review",
			in.TodoID, d.targetReviewID, d.targetReviewRound, d.targetTaskRound, in.ReviewID, reviewRound, currentRound,
		)
	}
	if in.RunState == "" && in.Outcome == "" {
		return nil
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if in.RunState == assistantwire.AutoReviewRunStateRunning {
		if in.StartedAt.IsZero() {
			return nil
		}
		if d.cannot() || d.ownerOverride() {
			return nil
		}
		deadline := effectiveReviewDeadline(in.StartedAt, in.DeadlineAt, fallbackTimeout)
		elapsed := max(0, now.Sub(in.StartedAt)).Round(time.Second)
		reviewer := cmp.Or(reviewerLabel(in.Launcher, in.Model), "reviewer")
		return fmt.Errorf(
			"cannot accept task %s while independent auto-review is still running (reviewer %s, elapsed %s, deadline %s): "+
				"wait for the review to finish (or use cancelled/rework/needs_user if you need to intervene, accepted with user_check=true to hand verification to the owner, or a verified owner decision)",
			in.TodoID, reviewer, elapsed, deadline.UTC().Format(time.RFC3339),
		)
	}
	if acceptReviewStale(in, reviewRound, currentRound) {
		return nil
	}
	blocking, failed := acceptReviewBlocking(in), acceptReviewFailed(in)
	if !blocking && !failed {
		return nil
	}
	if d.structuredDisposition() {
		return reviewDispositionCoverage(in, d)
	}
	state := "failed"
	if blocking {
		state = "blocking"
	}
	return fmt.Errorf(
		"cannot accept task %s while the current round's independent auto-review is %s (state=%s, outcome=%s): "+
			"review it again, send the work back with rework, escalate needs_user, request owner verification (user_check=true), "+
			"defer to a linked follow-up with deferred_scope and follow_up_todo_id that covers the review findings, "+
			"name an open covered_by_todo_id that covers them, name a verified owner decision, or record an explicit structured auto_review_waiver reason explaining acceptance",
		in.TodoID, state, in.RunState, in.Outcome,
	)
}
