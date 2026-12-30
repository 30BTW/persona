package assistantwire

import "time"

// ReworkDispatch tracks one review rework delivery attempt until its send receipt and the
// matching worker turn are both observed. Persisting it with the auto-review ledger lets a
// turn event that arrives before the send returns join the later delivery receipt instead of
// being dropped; the receipt and the turn together confirm the new work round.
//
// Every attempt is bound to the exact review run/round, a monotonic attempt sequence/token and
// the non-empty target (machine, session) chosen before the attempt is registered. A receipt or
// early turn that does not match the full tuple is ignored, so an offline async receipt from an
// old attempt can never consume a newer pending attempt.
type ReworkDispatch struct {
	PendingAt      time.Time `json:"pending_at,omitzero"`
	PendingSession string    `json:"pending_session,omitempty"`
	PendingMachine string    `json:"pending_machine,omitempty"`
	TurnSeenAt     time.Time `json:"turn_seen_at,omitzero"`
	// TurnMachine/TurnSession record the exact source of the early turn so it joins only the
	// receipt targeting the same worker (including a replacement worker B after a takeover).
	TurnMachine  string       `json:"turn_machine,omitempty"`
	TurnSession  string       `json:"turn_session,omitempty"`
	ReviewID     AutoReviewID `json:"review_id,omitempty"`
	ReviewRound  int          `json:"review_round,omitempty"`
	AttemptSeq   int          `json:"attempt_seq,omitempty"`
	AttemptToken string       `json:"attempt_token,omitempty"`
}

// IsZero reports whether no delivery attempt or early turn observation is held.
func (d ReworkDispatch) IsZero() bool {
	return d.PendingAt.IsZero() && d.TurnSeenAt.IsZero() && d.PendingSession == "" && d.PendingMachine == "" &&
		d.TurnSession == "" && d.TurnMachine == "" && d.ReviewID == "" && d.AttemptToken == ""
}

// MatchesTarget reports whether source (machine, session) is exactly this attempt's bound target.
func (d ReworkDispatch) MatchesTarget(machine, session string) bool {
	return machine != "" && session != "" && d.PendingMachine == machine && d.PendingSession == session
}

// EscalationWatch caches the first turn of a replacement candidate that arrives in the window between launching
// the escalation handoff and binding its confirmed rework target. The cached source joins only when it matches the
// bound new target; an old worker's early event is retained but never joins.
type EscalationWatch struct {
	StartedAt   time.Time    `json:"started_at,omitzero"`
	ReviewID    AutoReviewID `json:"review_id,omitempty"`
	ReviewRound int          `json:"review_round,omitempty"`
	PriorToken  string       `json:"prior_token,omitempty"`
	TurnMachine string       `json:"turn_machine,omitempty"`
	TurnSession string       `json:"turn_session,omitempty"`
	TurnSeenAt  time.Time    `json:"turn_seen_at,omitzero"`
}

// ReworkState is the rework delivery and confirmation state embedded in an auto-review ledger record.
type ReworkState struct {
	ReworkStartedAt     time.Time `json:"rework_started_at,omitzero"`
	ReworkDispatchedAt  time.Time `json:"rework_dispatched_at,omitzero"`
	ReworkTargetSession string    `json:"rework_target_session,omitempty"`
	ReworkTargetMachine string    `json:"rework_target_machine,omitempty"`
	// ReworkAttemptSeq is the monotonic sequence of registered delivery attempts, kept outside the
	// cleared pending record so retries never reuse an attempt number.
	ReworkAttemptSeq int              `json:"rework_attempt_seq,omitempty"`
	ReworkDispatch   ReworkDispatch   `json:"rework_dispatch,omitzero"`
	Escalation       *EscalationWatch `json:"escalation,omitempty"`
}

// ConfirmedTarget reports the confirmed delivery target tuple and dispatch time.
func (r ReworkState) ConfirmedTarget() (machine, session string, since time.Time, ok bool) {
	if r.ReworkDispatchedAt.IsZero() || r.ReworkTargetMachine == "" || r.ReworkTargetSession == "" {
		return "", "", time.Time{}, false
	}
	return r.ReworkTargetMachine, r.ReworkTargetSession, r.ReworkDispatchedAt, true
}

// ReworkDeliveryState says whether a manual rework instruction reached its agent.
type ReworkDeliveryState string

const (
	ReworkNotSent ReworkDeliveryState = "not_sent"
	ReworkSent    ReworkDeliveryState = "sent"
	// ReworkUnknown means the instruction may have arrived, so it must not be sent again blindly.
	ReworkUnknown ReworkDeliveryState = "unknown"
)

// ManualRework is stored in the review JSON alongside its note and checks.
// An empty value means this review predates receipts or uses a different route.
type ManualRework struct {
	Attempt string              `json:"attempt"`
	State   ReworkDeliveryState `json:"state"`
	Machine string              `json:"machine,omitempty"`
	Session string              `json:"session,omitempty"`
	Reason  string              `json:"reason,omitempty"`
}
