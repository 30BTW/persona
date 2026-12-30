package book

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// ReviewParked is the verdict and ledger state of a parked task.
const ReviewParked = "parked"

// What a parked task waits on (task_review waiting_on).
const (
	ParkOwnerPriority = "owner_priority" // legacy reads only; new owner decisions use needs_user
	ParkSomeoneElse   = "someone_else"   // another person has to do or answer something
	ParkExternalEvent = "external_event" // something outside has to happen (a release, a result, a fix upstream)
)

// Parked is what a parked task waits for, as the apps get it on the to-do (supervision.parked): the reason in one
// sentence, until when, what kind of thing it waits on, and its unchanged reading count
// (1: the initial reading; legacy records retain their consecutive-park budget).
type Parked struct {
	OwnerDate        bool                  `json:"-"` // validated against a current decision, never accepted from the caller
	WaitReading      *ParkWaitReading      `json:"-"`
	WatchStopped     bool                  `json:"watch_stopped,omitempty"`
	WatchObservation *ParkWatchObservation `json:"watch_observation,omitempty"`
	Reason           string                `json:"reason"`
	Until            time.Time             `json:"until"`
	WaitingOn        string                `json:"waiting_on"`
	Count            int                   `json:"count"`
	Evidence         *ParkEvidence         `json:"evidence,omitempty"`
	Handoff          *TaskHandoffTarget    `json:"handoff,omitempty"`
}

// Parking is what holds v parked now: its latest review, when the ledger's state is parked and that review parked it.
// nil when it is not parked.
func (v *Supervision) Parking() *TaskReview {
	if v == nil || v.State != ReviewParked || len(v.Reviews) == 0 {
		return nil
	}
	if r := &v.Reviews[len(v.Reviews)-1]; r.Verdict == ReviewParked {
		return r
	}
	return nil
}

// ParkedOf is v's parking as the apps get it; nil when it is not parked.
func (v *Supervision) ParkedOf() *Parked {
	r := v.Parking()
	if r == nil {
		return nil
	}
	p := &Parked{WaitReading: r.WaitReading, Reason: r.Reason, Until: r.Until, WaitingOn: r.WaitingOn, Count: max(1, r.Parks), Evidence: r.Evidence.Clone(), WatchObservation: r.WatchObservation, WatchStopped: r.WatchStopped}
	if r.Handoff != nil {
		target := r.Handoff.Target
		p.Handoff = &target
	}
	return p
}

// DecidedPark is the latest park of v that a recorded decision ended (parkDecided), whatever was reviewed since: a
// review that followed it, parking it again included, does not mean its supervisor heard of the decision, so the
// decision is told until a supervision message carried it (DecidedTold). nil when no park of v was ended so.
func (v *Supervision) DecidedPark() *TaskReview {
	if v == nil {
		return nil
	}
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		if r := &v.Reviews[i]; r.Verdict == ReviewParked && r.Decided != "" {
			return r
		}
	}
	return nil
}

// LegacyOwnerPriorityReview is the latest review's old owner-priority park, not a new question or owner consent.
// Keep identifying it after reconciliation or an answer: its old recommendation must not become a default.
func (v *Supervision) LegacyOwnerPriorityReview() *TaskReview {
	if v == nil || len(v.Reviews) == 0 {
		return nil
	}
	r := &v.Reviews[len(v.Reviews)-1]
	if r.Verdict == ReviewParked && r.WaitingOn == ParkOwnerPriority {
		return r
	}
	return nil
}

// DecisionPark also recognizes the legacy owner wait moved to needs_user, until a real review replaces it.
func (v *Supervision) DecisionPark() *TaskReview {
	if r := v.Parking(); r != nil {
		return r
	}
	if v != nil && v.State == ReviewNeedsUser {
		if r := v.LegacyOwnerPriorityReview(); r != nil && r.Decided == "" {
			return r
		}
	}
	return nil
}

type ParkWatch = db.ParkWatchCondition

type ParkWatchObservation = db.ParkWatchObservation

type AutomaticPark struct {
	Dependency string    `json:"dependency"`
	Turn       string    `json:"turn"`
	Count      int       `json:"count"`
	FirstAt    time.Time `json:"first_at"`
	SummaryDay string    `json:"summary_day,omitempty"`
	SummaryTo  string    `json:"summary_to,omitempty"`
}

var CloseoutSource = lazyre.New(`https?://[^\s<>"]+`)

var CloseoutOwnPRWork = lazyre.New(`(?i)\b(?:my|our|own)\s+(?:(?:final|upstream)\s+)*(?:review|merge|merging)\b|\b(?:i|we)\s+(?:(?:will|must|need to|have to)\s+)?(?:review|merge|finish|complete|fix|test|verify|deploy)\b|\b(?:review|merge|merging)\s+by\s+(?:me|us)\b`)

// ParkDelayState is the original park kept on the consent review. The arguments already passed readPark, so answering
// the card never re-reads model input or invents a new deadline after a restart. ConsumedAt makes a repeated answer
// idempotent and records that this exact consent round produced (or refused) the park.
type ParkDelayState struct {
	Reason    string        `json:"reason"`
	Until     time.Time     `json:"until"`
	WaitingOn string        `json:"waiting_on"`
	Evidence  *ParkEvidence `json:"evidence"`
	// Supervisor is the conversation that submitted the original park; the consent review is still its decision.
	Supervisor string     `json:"supervisor,omitempty"`
	Choice     string     `json:"choice,omitempty"`
	ConsumedAt *time.Time `json:"consumed_at,omitempty"`
	DidPark    bool       `json:"did_park,omitempty"`
}

// AgentWaitState is the Agent-owned half of one parked review. The condition itself stays in Evidence; this record
// names the exact worker and tracks the deterministic wake. It is persisted with the supervision ledger so a hub
// restart neither loses nor duplicates the wake.
type AgentWaitState struct {
	Background     string    `json:"background_task,omitempty"`
	ID             string    `json:"id"`
	Machine        string    `json:"machine"`
	Session        string    `json:"session"`
	PreviousKind   string    `json:"previous_kind,omitempty"`
	PreviousOn     string    `json:"previous_on,omitempty"`
	Outcome        string    `json:"outcome,omitempty"`
	Failure        string    `json:"failure,omitempty"`
	WakeSentAt     time.Time `json:"wake_sent_at,omitzero"`
	NextAttemptAt  time.Time `json:"next_attempt_at,omitzero"`
	LastError      string    `json:"last_error,omitempty"`
	Fallback       bool      `json:"fallback,omitempty"`
	RefusalPending bool      `json:"refusal_pending,omitempty"`
	DialogNotified bool      `json:"dialog_notified,omitempty"`
	// NotifySupervisor copies this linked wait's terminal result to the supervisor whose park the Agent adopted.
	NotifySupervisor bool `json:"notify_supervisor,omitempty"`
}

func (w *AgentWaitState) Clone() *AgentWaitState {
	if w == nil {
		return nil
	}
	out := *w
	return &out
}

func (w *AgentWaitState) Identity() string {
	if w == nil {
		return ""
	}
	return w.ID
}

func (w *AgentWaitState) Due(now time.Time) bool {
	return w.WakeSentAt.IsZero() && (w.NextAttemptAt.IsZero() || !now.Before(w.NextAttemptAt))
}

type ParkDeployment = deployverify.Target

type ParkDeploymentObservation = deployverify.Observation

func ParkedDeployment(p *TaskReview) (ParkDeployment, bool) {
	if p == nil || p.Handoff != nil || p.WaitingOn != ParkExternalEvent || p.Evidence == nil || p.Evidence.Deploy == nil {
		return ParkDeployment{}, false
	}
	d := *p.Evidence.Deploy
	return d, deployverify.ValidTarget(d)
}

func (v *Supervision) ParkDeploymentDetail() string {
	if v == nil || v.State != ReviewPending || v.PendingSince == nil || len(v.Reviews) == 0 {
		return ""
	}
	p := &v.Reviews[len(v.Reviews)-1]
	d, bound := ParkedDeployment(p)
	o := p.DeployObservation
	if !bound || !o.HasBuild() || !o.PendingSince.Equal(v.PendingSince.Truncate(time.Microsecond)) {
		return ""
	}
	return deployverify.ObservationDetail(o, d)
}
