package book

import (
	"crypto/rand"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The ledger states and verdicts a review records.
const (
	ReviewPending   = "pending_review"
	ReviewUserCheck = "user_check"
	ReviewAccepted  = "accepted"
	ReviewRework    = "rework"
	ReviewNeedsUser = "needs_user"
	ReviewCancelled = "cancelled"
)

// MaxReworkRounds is the default strict circuit breaker for consecutive stalled/low-ROI rework rounds
// (repeated_error, low_roi_edge, or legacy unspecified rework) when assistant.max_rework_rounds is unset.
const MaxReworkRounds = 2

// MaxTotalReworkRounds is the overall safety valve across all rework kinds (including external_input
// and substantive_new) to prevent runaway supervision loops.
const MaxTotalReworkRounds = 10

// Supervision is a supervised task's ledger, as the apps get it on the todo (supervision).
type Supervision struct {
	TransferID        string                   `json:"-"` // private identity of the last explicit handoff
	AcceptanceRecheck *AcceptanceRecheckStatus `json:"acceptance_recheck,omitempty"`
	Supervisor        string                   `json:"supervisor"`                  // the conversation currently supervising it
	SupervisorSource  string                   `json:"supervisor_source,omitempty"` // "plan" for a planned leader assignment; "explicit" after a move
	DoneWhen          []string                 `json:"done_when"`
	Criteria          []db.TodoCriterion       `json:"criteria"`
	ExpectMinutes     int                      `json:"expect_minutes,omitempty"`
	State             string                   `json:"state"` // "" going on, or one of review*
	// Parked: what a parked task waits for (parked.go); nil unless State is parked. Read off its latest review each time
	// the ledger is copied, not kept on its own.
	Parked              *Parked      `json:"parked,omitempty"`
	Round               int          `json:"round"`                           // total reworks so far
	StalledReworkRounds int          `json:"stalled_rework_rounds,omitempty"` // consecutive stalled/low-ROI reworks
	Reviews             []TaskReview `json:"reviews"`
	// AutoReview is the latest independent review of its change (supervise_autoreview.go, #2173); nil when none ran.
	AutoReview *AutoReview `json:"auto_review,omitempty"`
	// AutoReviewRunning is a wire-only projection derived from AutoReview.State == "running" (never persisted separately).
	AutoReviewRunning bool `json:"auto_review_running,omitempty"`
	// Waits: the done judge found the latest stretch of work stopped on a decision only the owner can make (verdict
	// needs_user, #1277). While it holds, task_review accepted is refused: closing the task would lose the decision.
	// Its agent working again, or any review, clears it. nil when the last judgment said otherwise.
	Waits *OwnerWait `json:"waits,omitempty"`
	// PendingSince: when the task entered pending_review (updateSupervision keeps it: set on the way in, kept while the
	// review waits, gone on the way out). The apps list a review younger than an hour with the tasks in progress, as
	// its supervisor's to do, and an older one under Needs you (docs/assistant/unified-entry.md "Needs you and In
	// progress"). nil in every other state, and for a task that waited for review before the hub kept the time.
	PendingSince *time.Time `json:"pending_since,omitempty"`
	// FollowedUpAt records a successful supervisor review or Agent send, not an automatic judgment or progress report.
	FollowedUpAt *time.Time `json:"followed_up_at,omitempty"`
	// CardlessToldAt: when the watch handed this pending_review round back to its supervisor because it waits on the
	// owner with no card they can answer (supervise_cardless.go); one hand-back per review round, nil outside
	// pending_review and on every new review round.
	CardlessToldAt *time.Time `json:"cardless_told_at,omitempty"`
	ResumedAt      *time.Time `json:"resumed_at,omitempty"`
	// QuietUntil/QuietSince are the bounded Agent-declared quiet window and its cumulative anchor.
	QuietUntil *time.Time `json:"quiet_until,omitempty"`
	QuietSince *time.Time `json:"quiet_since,omitempty"`
	UpdatedAt  time.Time  `json:"updated_at"`
	// Progress: what its agent last reported to the supervisor (report_to_supervisor, agent_control.go). A live
	// reading kept in memory only (the next report brings it back after a restart), and apart from UpdatedAt, which
	// names the review a task waits for.
	Progress      *TaskProgress          `json:"progress,omitempty"`
	Investigation *InvestigationFindings `json:"investigation_findings,omitempty"`
	// OwnerWork keeps the latest authenticated owner instruction and Persona assignment per linked Agent session.
	// The instruction excerpts stay private to the ledger.
	OwnerWork []OwnerSessionWork `json:"-"`
	// Transient validated bytes for this process's next ledger write; never marshaled. row()
	// attaches them only while the latest review is still the one they were prepared for.
	DecisionAskKey string                  `json:"-"`
	DecisionImages []db.DecisionImageInput `json:"-"`
	HasDoneWhen    bool                    `json:"-"`
}

// Assigned records a current ownership decision, rather than a pre-policy legacy ledger.
func (v *Supervision) Assigned() bool {
	return v != nil && v.Supervisor != "" && v.SupervisorSource != ""
}

// TaskProgress is a supervised task's agent's latest report: its kind, the step it is on of how many (0: not said),
// what it said in a line, and when. Line and Detail are for the apps only (#3181): no prompt, supervision message,
// briefing, card or push reads them.
type TaskProgress struct {
	// Evidence retains explicit report artifacts for wait-progress comparison, never report timestamps.
	Evidence []string `json:"evidence,omitempty"`
	Kind     string   `json:"kind"`
	Step     int      `json:"step,omitempty"`
	Steps    int      `json:"steps,omitempty"`
	Text     string   `json:"text"`
	// Line: the report paraphrased in one sentence in the user's language (report_line.go), for the Progress row; ""
	// until the model wrote it, and for good when there is no model or it failed (the apps show Text).
	Line string `json:"line,omitempty"`
	// Detail: the report as the agent wrote it (Markdown, at most 2000 characters), for the task's details; "" when it
	// is Text (one line of at most 200 characters).
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
	// machine and session name the Agent that sent this report (in memory only, never on the wire), so a done report
	// only settles left-over shells of the Agent that wrote it (#16418).
	Machine string `json:"-"`
	Session string `json:"-"`
}

// TaskReview is one review: the assistant's verdict, with each criterion's evidence or gap.
type TaskReview struct {
	Delivery    assistantwire.ManualRework `json:"rework_delivery,omitzero"`
	DecisionKey string                     `json:"decision_key,omitempty"`
	// WaitReading persists progress across Agent turns and manager restarts.
	WaitReading         *ParkWaitReading `json:"wait_reading,omitempty"`
	At                  time.Time        `json:"at"`
	Verdict             string           `json:"verdict"`
	By                  string           `json:"by,omitempty"`                    // "reviewer": the independent reviewer's rework (#2173); "judge": the done judge's own acceptance (#3128); "" the supervisor's
	Round               int              `json:"round,omitempty"`                 // the total rework round it started (rework)
	ReworkKind          string           `json:"rework_kind,omitempty"`           // external_input, substantive_new, repeated_error, low_roi_edge (rework)
	QualityDefect       bool             `json:"quality_defect,omitempty"`        // substantive_new attributed to an in-scope defect
	StalledReworkRounds int              `json:"stalled_rework_rounds,omitempty"` // consecutive stalled/low-ROI rework rounds after this rework
	Checks              []ReviewCheck    `json:"checks,omitempty"`
	Note                string           `json:"note,omitempty"`
	// UserCheck: an accepted review that still wants the owner to look themselves (task_review user_check): its
	// "Please verify" waits for them instead of being passed by the supervisor (acceptance_supervisor.go, #3240).
	UserCheck            bool                                `json:"user_check,omitempty"`
	Links                []VisualLink                        `json:"links,omitempty"`
	Link                 string                              `json:"link,omitempty"` // Deliverable named by the supervisor for owner verification.
	Cannot               bool                                `json:"cannot,omitempty"`
	VerifiedDelivery     *ReviewDelivery                     `json:"verified_delivery,omitempty"`
	DeliveryRecheck      *DeliveryRecheck                    `json:"delivery_recheck,omitempty"`
	DeliveryVerification *assistantwire.DeliveryVerification `json:"delivery_verification,omitempty"`
	// UnconfirmedOwnerInstructions records the number of linked sessions with an owner instruction outside the last assignment.
	UnconfirmedOwnerInstructions int `json:"unconfirmed_owner_instructions,omitempty"`
	// DeferredScope, FollowUpTodoID, and FollowUpMode record what an accepted review handed back or disposed of separately.
	DeferredScope  string `json:"deferred_scope,omitempty"`
	FollowUpTodoID string `json:"follow_up_todo_id,omitempty"`
	FollowUpMode   string `json:"follow_up_mode,omitempty"`
	// AutoReviewDisposition records the explicit structured disposition that let an accepted review pass an
	// active running/blocking/failed independent auto-review gate.
	AutoReviewDisposition *assistantwire.AutoReviewDisposition `json:"auto_review_disposition,omitempty"`
	// A needs_user review's decision (#3804, decision.go): why only the owner can decide, what is to be decided, the
	// option recommended, the options (the recommended first) and what waiting costs.
	WhyOwner       string                     `json:"why_owner,omitempty"`
	Headline       string                     `json:"headline,omitempty"`
	Reason         string                     `json:"reason,omitempty"`
	EvidenceDetail string                     `json:"evidence_detail,omitempty"`
	VisualEvidence *acceptance.VisualEvidence `json:"visual_evidence,omitempty"`
	Recommend      string                     `json:"recommend,omitempty"`
	Options        []DecisionOption           `json:"options,omitempty"`
	CostOfWaiting  string                     `json:"cost_of_waiting,omitempty"`
	CanWait        bool                       `json:"can_wait,omitempty"`
	// ParkDelay is the original park held on an internal-delay consent decision (#24561). It is nil for an ordinary
	// needs_user review. ConsumedAt is set when the owner answers; only an explicit "agree" appends the park below.
	ParkDelay *ParkDelayState `json:"park_delay,omitempty"`
	// Deadline and Reversible: the needs_user decision's deadline and whether its recommendation can be undone, as the
	// supervisor's task_review said them (decision_deadline.go); absent when it gave none, and on reviews from before
	// they were kept.
	Deadline   *time.Time `json:"deadline,omitempty"`
	Reversible *bool      `json:"reversible,omitempty"`
	// A parked review's (parked.go): until when it waits, what kind of thing it waits on (Reason says what), how many
	// identical wait readings this one records (legacy: parks without a turn), and when parked_due was delivered.
	Until     time.Time `json:"until,omitzero"`
	WaitingOn string    `json:"waiting_on,omitempty"`
	Parks     int       `json:"parks,omitempty"`
	DueAt     time.Time `json:"due_at,omitzero"`
	// DueResends: how many times its parked_due was told again because no task_review followed the reminder.
	DueResends        int                       `json:"due_resends,omitempty"`
	DueDeliveredAt    time.Time                 `json:"due_delivered_at,omitzero"`
	WatchStopped      bool                      `json:"watch_stopped,omitempty"`
	WatchObservation  *ParkWatchObservation     `json:"watch_observation,omitempty"`
	DeployObservation ParkDeploymentObservation `json:"deploy_observation,omitzero"`
	// ParkEndedAt is recorded when this wait is replaced or resolved, so its time is excluded from stalled checks.
	ParkEndedAt time.Time `json:"park_ended_at,omitzero"`
	// ParkRestoredAt records the last unrelated turn that returned this review to waiting.
	ParkRestoredAt time.Time `json:"park_restored_at,omitzero"`
	// Evidence is absent on legacy parks. A new park records its external wait, inspected source receipt and
	// recording conversation here, in the existing Reviews JSON; it needs no new state store.
	Evidence *ParkEvidence `json:"evidence,omitempty"`
	// AgentWait is present only for a wait the executing Agent registered itself (wait_until).
	AgentWait *AgentWaitState `json:"agent_wait,omitempty"`
	// Automatic keeps closeout admission and its unchanged-dependency streak in the existing review JSON.
	Automatic *AutomaticPark `json:"automatic,omitempty"`
	// Reply is the source receipt that ended this exact park, committed with the pending-review transition.
	Reply *connectorwire.LarkReplyObservation `json:"reply,omitempty"`
	// ExternalPR is this external-event park's observed object, independent of the task's PR associations.
	ExternalPR *ExternalPRObservation `json:"external_pr,omitempty"`
	// ExternalIssue is the last read of the GitHub issue this park's evidence names (park_issue_wake.go, #14050).
	ExternalIssue *ExternalIssueObservation `json:"external_issue,omitempty"`
	// Decided: the owner's decision (its id) that ended this park before its time (parkDecided, parked.go), and
	// DecidedTold: when a supervision message carried that to the supervisor.
	Decided     string    `json:"decided,omitempty"`
	DecidedTold time.Time `json:"decided_told,omitzero"`
	// RestateAt: when the hub handed this needs_user back to its supervisor because the owner could not answer it
	// (undecidable, or owner_cannot_answer): told once.
	RestateAt time.Time `json:"restate_at,omitzero"`
	// RecheckAt: when this decision went back to its supervisor to confirm stale facts. While it is the latest review,
	// the old round is neither shown nor answerable; a fresh needs_user review starts a new round (decision.go).
	RecheckAt time.Time `json:"recheck_at,omitzero"`
	// OwnerResponse: the fixed answer the owner gave its decision (decide_yourself, not_what_i_asked, explain_first)
	// and when; HoldReleased: after not_what_i_asked, the supervisor sent the task's agent on again.
	OwnerResponse   string    `json:"owner_response,omitempty"`
	OwnerResponseAt time.Time `json:"owner_response_at,omitzero"`
	HoldReleased    bool      `json:"hold_released,omitempty"`
	// Handoff is an internal wait recorded after session.send was acknowledged.
	Handoff *TaskHandoff `json:"handoff,omitempty"`
	// SupersededReason records the supervisor's natural-language reason when this task_review superseded an earlier
	// pending needs_user decision without fabricating an owner selection (#13112).
	SupersededReason string `json:"superseded_reason,omitempty"`
	// OutwardPreviousState is the state before an automated outward-promise decision.
	OutwardPreviousState string `json:"outward_previous_state,omitempty"`
	// WithdrewNeedsUser: this accepted review is the supervisor taking back the needs_user it had raised
	// (task_review withdraw_needs_user): no owner answered it, and nothing was pushed or carded for it.
	WithdrewNeedsUser bool `json:"withdrew_needs_user,omitempty"`
}

// OwnerWait is a judgment that a supervised task's stretch of work (begun at Work) stopped on a decision its agent
// says is the owner's: when it was judged and the judge's reason. It goes to the supervisor, never straight to the
// owner (noteOwnerWait). PushPending and NotifiedAt are what earlier versions recorded of their own push to the owner;
// they are read and kept, never set. CardlessToldAt records this wait's own card-less hand-back independently of the
// pending_review round marker on Supervision. InteractionID names the exact pending ask_user card this wait is bound
// to; the answer to that card ends the wait.
type OwnerWait struct {
	Work           time.Time  `json:"work"`
	At             time.Time  `json:"at"`
	Reason         string     `json:"reason,omitempty"`
	PushPending    bool       `json:"push_pending,omitempty"`
	NotifiedAt     *time.Time `json:"notified_at,omitempty"`
	CardlessToldAt *time.Time `json:"cardless_told_at,omitempty"`
	InteractionID  string     `json:"interaction_id,omitempty"`
}

type ReviewCheck = assistantwire.ReviewCheck

// Header retains ownership and the terminal verdict for the direction tree,
// cancellation and dependency checks. Do not retain the review backing array.
func (v *Supervision) Header() *Supervision {
	if v == nil {
		return nil
	}
	out := &Supervision{TransferID: v.TransferID, Supervisor: v.Supervisor, SupervisorSource: v.SupervisorSource, State: v.State, Round: v.Round, UpdatedAt: v.UpdatedAt, ExpectMinutes: v.ExpectMinutes, HasDoneWhen: len(v.DoneWhen) > 0}
	if n := len(v.Reviews); n > 0 {
		r := v.Reviews[n-1]
		out.Reviews = []TaskReview{{At: r.At, Verdict: r.Verdict, By: r.By, UserCheck: r.UserCheck, Note: r.Note}}
	}
	return out
}

func (out *Supervision) setRecheck(v *Supervision) {
	out.AcceptanceRecheck = nil
	if p := PendingDeliveryRecheck(v); p != nil {
		out.AcceptanceRecheck = &AcceptanceRecheckStatus{Reason: p.Reason, RequestedAt: p.At, Queued: p.QueuedAt != nil}
	}
}

func (p *TaskProgress) View() *TaskProgress {
	if p == nil || IsCodexRouteProgress(p) {
		return nil
	}
	out := *p
	out.Evidence = slices.Clone(p.Evidence)
	return &out
}

// View borrows review history: use it on a ledger the caller owns (a fresh decode, a copyTodoLocked snapshot).
// Writers clone before editing and replace the ledger under the book lock; a book row leaves the lock through clone.
func (v *Supervision) View() *Supervision {
	if v == nil {
		return nil
	}
	out := *v
	out.DecisionAskKey, out.DecisionImages = "", nil
	out.setRecheck(v)
	if len(v.Criteria) == len(v.DoneWhen) {
		out.Criteria = slices.Clone(v.Criteria)
	} else {
		out.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	}
	if out.Criteria == nil {
		out.Criteria = []db.TodoCriterion{}
	}
	out.Progress = v.Progress.View()
	out.AutoReviewRunning = out.AutoReview != nil && out.AutoReview.State == AutoRunning
	out.Parked = out.ParkedOf()
	if out.Reviews == nil {
		out.Reviews = []TaskReview{}
	}
	out.DoneWhen = append([]string{}, v.DoneWhen...)
	return &out
}

func (v *Supervision) Clone() *Supervision {
	if v == nil {
		return nil
	}
	out := *v
	out.DecisionAskKey, out.DecisionImages = "", nil
	out.setRecheck(v)
	out.DoneWhen = slices.Clone(v.DoneWhen)
	out.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	out.Reviews = make([]TaskReview, len(v.Reviews))
	for i, r := range v.Reviews {
		out.Reviews[i] = r
		if r.WaitReading != nil {
			reading := *r.WaitReading
			reading.Criteria = slices.Clone(reading.Criteria)
			reading.Artifacts = slices.Clone(reading.Artifacts)
			out.Reviews[i].WaitReading = &reading
		}
		if r.ParkDelay != nil {
			delay := *r.ParkDelay
			delay.Evidence = r.ParkDelay.Evidence.Clone()
			delay.ConsumedAt = OwnCopy(r.ParkDelay.ConsumedAt)
			out.Reviews[i].ParkDelay = &delay
		}
		if r.WatchObservation != nil {
			o := *r.WatchObservation
			o.Failure = OwnCopy(o.Failure)
			out.Reviews[i].WatchObservation = &o
		}
		out.Reviews[i].Handoff = OwnCopy(r.Handoff)
		out.Reviews[i].Checks = slices.Clone(r.Checks)
		for j := range out.Reviews[i].Checks {
			out.Reviews[i].Checks[j].Artifacts = slices.Clone(r.Checks[j].Artifacts)
		}
		out.Reviews[i].Options = slices.Clone(r.Options)
		out.Reviews[i].VisualEvidence = r.VisualEvidence.Clone()
		out.Reviews[i].Evidence = r.Evidence.Clone()
		out.Reviews[i].AgentWait = r.AgentWait.Clone()
		out.Reviews[i].Automatic = OwnCopy(r.Automatic)
		out.Reviews[i].Reply = OwnCopy(r.Reply)
		out.Reviews[i].ExternalPR = OwnCopy(r.ExternalPR)
	}
	if out.DoneWhen == nil {
		out.DoneWhen = []string{}
	}
	out.Progress = v.Progress.View()
	out.OwnerWork = make([]OwnerSessionWork, len(v.OwnerWork))
	for i, w := range v.OwnerWork {
		out.OwnerWork[i] = w
		out.OwnerWork[i].Instruction = OwnCopy(w.Instruction)
	}
	if v.AutoReview != nil {
		a := *v.AutoReview
		a.OtherRepos = slices.Clone(v.AutoReview.OtherRepos)
		out.AutoReview = &a
	}
	out.AutoReviewRunning = out.AutoReview != nil && out.AutoReview.State == AutoRunning
	if v.Waits != nil {
		w := *v.Waits
		w.NotifiedAt = taskapp.CloneTime(v.Waits.NotifiedAt)
		w.CardlessToldAt = taskapp.CloneTime(v.Waits.CardlessToldAt)
		out.Waits = &w
	}
	out.PendingSince = taskapp.CloneTime(v.PendingSince)
	out.FollowedUpAt = taskapp.CloneTime(v.FollowedUpAt)
	out.CardlessToldAt = taskapp.CloneTime(v.CardlessToldAt)
	out.ResumedAt = taskapp.CloneTime(v.ResumedAt)
	out.QuietUntil = taskapp.CloneTime(v.QuietUntil)
	out.QuietSince = taskapp.CloneTime(v.QuietSince)
	out.Investigation = v.Investigation.Clone()
	out.Parked = out.ParkedOf()
	return &out
}

// StateOf is the review state that holds now: an accepted or cancelled task the user reopened goes on again, and a
// parked one that was closed is no longer parked.
func (v *Supervision) StateOf(t Todo) string {
	if v == nil {
		return ""
	}
	return taskapp.SupervisionEffectiveState(v.State, t.DoneAt != nil, v.Parking() != nil)
}

// ReviewerReworkRounds counts reviewer-triggered blocking rework rounds in the current task cycle (stopping at a
// prior non-user-check acceptance, cancellation, or reopen timestamp). Never reset by substantive_new and independent
// of assistant.max_rework_rounds so the hard 2-round automatic rework cap cannot be bypassed.
func (v *Supervision) ReviewerReworkRounds(reopenedAt *time.Time) int {
	if v == nil {
		return 0
	}
	return taskapp.ReviewerReworkRounds(reopenedAt, len(v.Reviews), func(i int) (time.Time, string, string, bool) {
		r := v.Reviews[i]
		return r.At, r.Verdict, r.By, r.UserCheck
	})
}

// ResetReopenedUserCheck mirrors the store's reopen and also reads rows written before the ledger reset was atomic.
// A review written after the reopen starts a fresh check.
func (t *Todo) ResetReopenedUserCheck(resetAt time.Time) {
	v := t.Supervision
	if t.DoneAt != nil || t.ReopenedAt == nil || v == nil || v.State != ReviewUserCheck {
		return
	}
	reviewedAt := v.UpdatedAt
	if UserCheckAsked(*t) {
		reviewedAt = v.Reviews[len(v.Reviews)-1].At
	}
	if reviewedAt.Before(*t.ReopenedAt) {
		t.Supervision = v.Clone()
		t.Supervision.State = ""
		t.Supervision.PendingSince = nil
		t.Supervision.UpdatedAt = askround.MaxTime(v.UpdatedAt, resetAt)
	}
}

// ActiveTimeSince discounts owner-wait intervals; the interval classification is ownerwait.Interval, and the
// overlap arithmetic stays in taskapp.ActiveTimeOutsideParks.
func (v *Supervision) ActiveTimeSince(since, now time.Time) time.Duration {
	return taskapp.ActiveTimeOutsideParks(since, now, len(v.Reviews), func(i int) (time.Time, time.Time) {
		r := v.Reviews[i]
		next, hasNext := time.Time{}, i+1 < len(v.Reviews)
		if hasNext {
			next = v.Reviews[i+1].At
		}
		return ownerwait.Interval(r.Verdict, r.UserCheck, r.At, r.ParkEndedAt, next, hasNext, v.State, v.UpdatedAt, now)
	})
}

func (v *Supervision) StalledReworkRoundsOf() int {
	if v == nil {
		return 0
	}
	return taskapp.StalledReworkRounds(v.Round, v.StalledReworkRounds, len(v.Reviews), func(i int) (string, bool, string, int, int) {
		r := v.Reviews[i]
		return r.Verdict, r.UserCheck, r.ReworkKind, r.Round, r.StalledReworkRounds
	})
}

func (v *Supervision) ReworkBlockedForPolicy(kind string, modelLed bool) (blocked, safetyCap bool, count int) {
	return v.ReworkBlockedWithLimit(kind, modelLed, MaxReworkRounds)
}

func (v *Supervision) ReworkBlockedWithLimit(kind string, modelLed bool, stalledCap int) (blocked, safetyCap bool, count int) {
	if v == nil {
		return false, false, 0
	}
	return taskapp.ReworkBlocked(v.Round, v.StalledReworkRoundsOf(), EffectiveMaxReworkRounds(stalledCap), kind, modelLed)
}

func (v *Supervision) ApplyReworkAccounting(kind string) (round, stalled int) {
	v.Round, v.StalledReworkRounds = taskapp.ApplyReworkAccounting(v.Round, v.StalledReworkRoundsOf(), kind)
	return v.Round, v.StalledReworkRounds
}

func (v *Supervision) Row(todoID string) db.TodoSupervisionRow {
	raw, err := json.Marshal(v.Reviews)
	if err != nil {
		raw = json.RawMessage{}
	}
	var auto json.RawMessage
	ownerWork, _ := json.Marshal(v.OwnerWork)
	if len(v.OwnerWork) == 0 {
		ownerWork = json.RawMessage("[]")
	}
	if v.AutoReview != nil {
		auto, _ = json.Marshal(StoredAutoReview{AutoReview: *v.AutoReview, WorkerSessionID: v.AutoReview.WorkerSessionID})
	}
	waits, investigation := taskapp.MarshalOptionalJSON(v.Waits), taskapp.MarshalOptionalJSON(v.Investigation)
	row := db.TodoSupervisionRow{TodoID: todoID, InvestigationFindings: investigation, Supervisor: v.Supervisor, SupervisorSource: v.SupervisorSource, DoneWhen: v.DoneWhen, Criteria: v.Criteria, ExpectMinutes: v.ExpectMinutes,
		State: v.State, Round: v.Round, Reviews: raw, AutoReview: auto, Waits: waits, OwnerWork: ownerWork,
		PendingSince: v.PendingSince, CardlessToldAt: v.CardlessToldAt, FollowedUpAt: v.FollowedUpAt, ResumedAt: v.ResumedAt, QuietUntil: v.QuietUntil, QuietSince: v.QuietSince, UpdatedAt: v.UpdatedAt,
		StateGuard: db.TodoSupervisionGuard{PriorAt: &v.UpdatedAt}}
	if len(v.Reviews) > 0 && v.DecisionAskKey != "" && v.Reviews[len(v.Reviews)-1].Verdict == ReviewNeedsUser {
		row.DecisionAskKey, row.DecisionImages = v.DecisionAskKey, v.DecisionImages
	}
	return row.WithTransferIntent(v.TransferID)
}

// DecisionOption is one option of a decision: its optional stable id, its localizable label, and what choosing it leads to.
type DecisionOption = assistantwire.TodoDecisionOption

// A new assignment has one identity across the ledger and every queue checkpoint.
func (v *Supervision) AssignSupervisor(lead string) {
	v.Supervisor, v.SupervisorSource, v.TransferID = lead, "explicit", rand.Text()
}

func (v *Supervision) ApplyChecks(checks []ReviewCheck, at time.Time, by string) {
	v.Criteria = taskapp.ApplyReviewChecks(v.DoneWhen, v.Criteria, checks, at, by)
}

// UserCheckAsked: the supervisor's last review accepted task t and still wants the owner to look (user_check, #3240).
func UserCheckAsked(t Todo) bool {
	v := t.Supervision
	if v == nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return r.Verdict == ReviewAccepted && r.UserCheck
}

// ReworkedSinceAccepted is how many times the task was sent back since it was last accepted (by anyone: a
// conversation, a task leader, the independent reviewer), the review just written counted when it is a rework and
// passed over when it is the acceptance being recorded. Out of the ledger's reviews, of which it keeps the last 20.
func (v Supervision) ReworkedSinceAccepted() int {
	n := 0
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		switch r := v.Reviews[i]; {
		case r.Verdict == ReviewRework:
			n++
		case r.Verdict == ReviewAccepted && i < len(v.Reviews)-1:
			return n
		}
	}
	return n
}

func EffectiveMaxReworkRounds(n int) int {
	return autonomy.EffectiveMaxReworkRounds(n, MaxReworkRounds, MaxTotalReworkRounds)
}

func IsCodexRouteProgress(p *TaskProgress) bool {
	return p != nil && taskapp.IsCodexRouteProgress(p.Kind, p.Text)
}

func (v *Supervision) LastParkWakeOn() *schedule.TaskWakeOn {
	if v == nil {
		return nil
	}
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		if r := &v.Reviews[i]; r.Verdict == ReviewParked && r.Evidence != nil && r.Evidence.WakeOn != nil {
			return r.Evidence.WakeOn
		}
	}
	return nil
}

// SupervisionFromRow is DecodeSupervision that keeps the rest of the ledger when its reviews do not read.
func SupervisionFromRow(r db.TodoSupervisionRow) *Supervision {
	if v := DecodeSupervision(r); v != nil {
		return v
	}
	r.Reviews = nil
	return DecodeSupervision(r)
}

// DecodeSupervision is the ledger of a row; nil when its reviews do not read.
func DecodeSupervision(r db.TodoSupervisionRow) *Supervision {
	v := &Supervision{TransferID: r.TransferIntentFor(r.Supervisor), Supervisor: r.Supervisor, SupervisorSource: r.SupervisorSource, DoneWhen: r.DoneWhen, Criteria: r.Criteria, ExpectMinutes: r.ExpectMinutes, State: r.State, Round: r.Round,
		PendingSince: r.PendingSince, CardlessToldAt: r.CardlessToldAt, FollowedUpAt: r.FollowedUpAt, ResumedAt: r.ResumedAt, QuietUntil: r.QuietUntil, QuietSince: r.QuietSince, UpdatedAt: r.UpdatedAt}
	if len(r.Reviews) != 0 && json.Unmarshal(r.Reviews, &v.Reviews) != nil {
		return nil
	}
	if len(r.OwnerWork) > 0 {
		_ = json.Unmarshal(r.OwnerWork, &v.OwnerWork)
	}
	v.StalledReworkRounds = v.StalledReworkRoundsOf()
	if len(r.InvestigationFindings) != 0 {
		if json.Unmarshal(r.InvestigationFindings, &v.Investigation) != nil || v.Investigation == nil {
			v.Investigation = &InvestigationFindings{Stale: true}
		}
	}
	if len(r.AutoReview) > 0 {
		var a StoredAutoReview
		if json.Unmarshal(r.AutoReview, &a) == nil {
			a.AutoReview.WorkerSessionID = a.WorkerSessionID
			v.AutoReview = &a.AutoReview
		}
	}
	if len(r.Waits) > 0 {
		var w OwnerWait
		if json.Unmarshal(r.Waits, &w) == nil {
			v.Waits = &w
		}
	}
	return v.View()
}
