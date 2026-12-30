package turns

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a turn on the ledger got: a done receipt (and then a judgment), an interrupted one (nothing to judge), or
// nothing (Before): it ended before the ledger began, before its agent was the task's or before the task was opened
// again, or its end was refused as the task stood (cancelled, a meeting's turn). The sweep makes nothing of such a
// turn again; an end that is told for it is handled as any first one.
const (
	Done        = "done"
	LoopNoop    = "loop_noop"
	Placeholder = "placeholder"
	Interrupted = "interrupted"
	Before      = "before"
)

// VerdictNeedsUser is the verdict that names an action only the owner can take.
const VerdictNeedsUser = "needs_user"

// TurnClose is the end a turn closed with: its runtime turn key and the node's time of the end, recovered set when the
// end was recovered from a missed start.
type TurnClose struct {
	Key       string
	At        time.Time
	Recovered bool `json:"-"`
}

// TaskDoneSignals are cheap hints found in the replies, handed to the model (never enough on their own).
type TaskDoneSignals struct {
	MergedPR bool `json:"merged_pr"`
	Build    bool `json:"build"`
}

// TaskDoneCheck is one judgment, as POST /api/v1/todos/{id}/done-check answers it.
type TaskDoneCheck struct {
	Run                  *db.TodoRun                         `json:"-"` // the execution observed before judging
	ClaimCurrent         []string                            `json:"-"` // before display clipping; current closeouts win over earlier ones
	ClaimEarlier         []string                            `json:"-"`
	FreshDeliveryGate    bool                                `json:"-"` // the owner explicitly requested a re-check
	Verdict              string                              `json:"verdict"`
	Reason               string                              `json:"reason"`
	WouldClose           bool                                `json:"would_close"`
	Skip                 string                              `json:"skip"` // why the automatic pass would not judge it now; "" when it would
	Replies              int                                 `json:"replies"`
	Signals              TaskDoneSignals                     `json:"signals"`
	Delivery             *stages.TodoDelivery                `json:"delivery,omitempty"`
	DeliveryVerification *assistantwire.DeliveryVerification `json:"delivery_verification,omitempty"`
	AutoCheck            *TaskAutoCheck                      `json:"auto_check,omitempty"`
	ReasonKey            string                              `json:"-"` // the i18n key of the hub's own reason, when it decided without the model
	SentinelTurn         bool                                `json:"-"` // the final reply was the runtime's whole-reply "No response requested." stand-in
	Work                 time.Time                           `json:"-"` // the start of the work it judges (applyTaskDone)
	Unlinked             []UnlinkedPane                      `json:"-"` // a supervisor can look up candidates for these panes when it receives the notice
}

// AutoCheckItem is one criterion check of a supervised task's done_when.
type AutoCheckItem struct {
	assistantwire.ReviewCheck
	Checkable bool `json:"checkable"`
}

// TaskAutoCheck is the judge's own criterion check when asked (taskDoneInput.Checks): each criterion in order with whether
// it can be checked from evidence, whether it is met and the evidence, and how far the work went out (a delivery state).
type TaskAutoCheck struct {
	Checks   []AutoCheckItem `json:"checks"`
	Delivery string          `json:"delivery"`
}

// Passed reports every criterion is checkable and met with evidence, and the work is live. A task with no criteria never
// passes: there is nothing to check it against.
func (c *TaskAutoCheck) Passed() bool {
	if c == nil || len(c.Checks) == 0 || c.Delivery != stages.DeliveryLive {
		return false
	}
	for _, x := range c.Checks {
		if !x.Checkable || !x.Met || strings.TrimSpace(x.Evidence) == "" {
			return false
		}
	}
	return true
}

// TaskTurn is the latest turn of a task that completion handling took up: which session's, the turn's end (Key; "" when
// its transcript named none), the item that opens it (Open: the prompt, when the transcript was read), the session's
// row then (Rev: the transcript's size; Seen: the row's time, which is its node's word for when the transcript was
// last written to), what it got (State), the stretch of work it closed (Work, as the judgment and the signals name
// it), the judgment written for it and the signal it raised. Receipt: a turn with no Key has its done receipt in the
// feed (a named one's receipt is found there by its id).
type TaskTurn struct {
	LoopNoop       *NativeLoopNoopStreak `json:"loop_noop,omitempty"`
	Machine        string                `json:"machine"`
	Session        string                `json:"session"`
	Key            string                `json:"key,omitempty"`
	Open           string                `json:"open,omitempty"`
	Rev            int64                 `json:"rev,omitempty"`
	Seen           time.Time             `json:"seen,omitzero"`
	RecoveredEndAt time.Time             `json:"recovered_end_at,omitzero"` // transcript end when the manager recovered a missed start
	State          string                `json:"state"`
	Work           time.Time             `json:"work"`
	At             time.Time             `json:"at"`
	Receipt        bool                  `json:"receipt,omitempty"`
	// JudgeFailures counts failed judgment passes while Judged is still nil; JudgeError keeps the latest service or
	// parse failure for diagnostics. Both survive a manager restart and reset when a new stretch of work starts.
	JudgeFailures int         `json:"judge_failures,omitempty"`
	JudgeError    string      `json:"judge_error,omitempty"`
	Judged        *TurnJudged `json:"judged,omitempty"`
	Signal        *TurnSignal `json:"signal,omitempty"`
	// Silent: the turn, taken up as interrupted, had no output at all (proto.TurnErrorNoOutput, or
	// proto.TurnErrorStopped when Persona's Stop interrupted it): what the Agent's row says of it.
	Silent  string      `json:"silent,omitempty"`
	Covered [][3]string `json:"covered,omitempty"`
	// Placeholder: the streak of consecutive placeholder-only turns this one continues.
	Placeholder *PlaceholderStreak `json:"placeholder,omitempty"`

	// judgedRef and signalRef identify the stored pointer this snapshot was read with. They are never serialized and
	// are compared by == only inside this package: an equal-content copy is a different object after a replacement.
	judgedRef *TurnJudged `json:"-"`
	signalRef *TurnSignal `json:"-"`
}

// TaskTurnsDoc is the ledger as it is kept: the turns by todo, and since when it is kept (a turn that ended before was
// handled, or not, by a manager that kept none: it is not taken up again).
type TaskTurnsDoc struct {
	Since            time.Time                 `json:"since"`
	Turns            map[string]TaskTurn       `json:"turns"`
	InboxEvents      map[string]TaskInboxEvent `json:"inbox_events,omitempty"`
	CloseDeclines    map[string]time.Time      `json:"close_declines,omitempty"`
	ResumedRecovered map[string]time.Time      `json:"resumed_recovered,omitempty"`
	UnconfirmedStart map[string]string         `json:"unconfirmed_start,omitempty"`
	// RoundsClosed is, by open task, when a judgment last closed its round (RecordJudgment, RoundClosed): kept with the
	// judgment, it outlives the turn, a restart and a round record that cannot be read (roundLink).
	RoundsClosed map[string]time.Time `json:"rounds_closed,omitempty"`
	// Started is, by open task, when its first round was heard to start, for the resumed mark it gets none of.
	Started map[string]time.Time `json:"started,omitempty"`
	// Directives tracks the latest whole-task supervisor directive/verdict timestamp per todo so stale
	// sigIdle/sigReport signals from prior turns or before the directive are retracted/suppressed.
	Directives map[string]time.Time `json:"directives,omitempty"`
	// AgentDirectives is the latest directive per agent of each task (TurnDirectives is never mutated in place).
	AgentDirectives map[string]supervisequeue.TurnDirectives `json:"agent_directives,omitempty"`
	// TurnHandled records the latest handled (delivered or retracted) turn-report/idle timestamps per todo so a late
	// sibling signal for the same turn does not re-wake the supervisor unless a new turn or failure occurs.
	TurnHandled map[string]supervisequeue.TurnHandledMark `json:"turn_handled,omitempty"`
}

// UnlinkedPane identifies the task link that produced the node's unavailable-history notice. Candidate
// conversations belong to the recipient's current inventory, never to this record.
type UnlinkedPane struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	LinkedAt  time.Time `json:"linked_at"`
}

// StartRow is the row of a session that showed its turn starting: its transcript's size and its time (Rev and
// UpdatedAt of proto.Session). Zero: not known (the hub's own turn start).
type StartRow struct {
	Rev        int64     `json:"-"`
	At         time.Time `json:"-"`
	NativeLoop bool      `json:"-"`
	GoalTurn   bool      `json:"-"` // Codex goal continuation, not an external wake; keeps a supervisor's park
	FromList   bool      `json:"-"`
}

// DeferredAction is the deferred result action the turn's judgment waits on, if any.
func (e TaskTurn) DeferredAction() *assistantwire.DeferredTaskAction {
	if e.State != Done || e.Judged == nil {
		return nil
	}
	return e.Judged.Deferred
}

// Owed reports the turn's judgment has what follows it not done yet.
func (e TaskTurn) Owed() bool { return e.State == Done && e.Judged != nil && e.Judged.Owed }

// JudgedWork is when the work that e's judgment is for began: later than e's own when the task was opened again and
// its agent resumed since.
func (e TaskTurn) JudgedWork() time.Time { return cmp.Or(e.Judged.Work, e.Work) }

// JudgmentRetryDue reports whether the judgment's next retry is due at now.
func (e TaskTurn) JudgmentRetryDue(now time.Time) bool {
	return e.Judged != nil && taskapp.JudgmentRetryDue(e.Judged.RetryAt, e.Judged.At, e.Judged.Err, e.Signal != nil && e.Signal.JudgeDown, TaskDoneRecoveryInterval, now)
}

// Settled reports nothing is left to do for the turn: it is judged (or has nothing to judge), what follows was done and
// what it raised was told.
func (e TaskTurn) Settled() bool {
	d := e.DeferredAction()
	return !e.Owed() && roundbind.TurnSettled(e.State == Done, e.Judged != nil, d != nil, d != nil && d.Outcome != "", e.Signal != nil, e.Signal != nil && e.Signal.Told != nil)
}

// Of reports e is the turn that ended at end in session c.
func (e TaskTurn) Of(c proto.Session, end TurnClose) bool {
	return end.Key != "" && e.Key == end.Key && e.Machine == c.MachineID && proto.SessionNamesID(c, e.Session)
}

// Stands reports the answer still stands for the row.
func (e TaskTurn) Stands(c proto.Session, items []proto.Item) bool {
	return taskapp.AnswerStands(e.Machine, e.Session, e.Seen, c, items)
}

// SameUnnamed reports the end is the same unnamed turn e had.
func (e TaskTurn) SameUnnamed(c proto.Session, items []proto.Item, end TurnClose) bool {
	return taskapp.SameUnnamedTurn(e.Key, e.State, e.Machine, e.Session, e.Open, e.Rev, e.Seen, c, items, end.Key, end.At)
}

// SameRow reports the row is still the one e took up.
func (e TaskTurn) SameRow(c proto.Session) bool {
	return e.State != Before && e.Rev != 0 && e.Rev == c.Rev && e.Machine == c.MachineID && e.Session == c.SessionID
}

// JudgedAt is when the turn's judgment was written, zero when it has none.
func (e TaskTurn) JudgedAt() time.Time {
	if e.Judged != nil {
		return e.Judged.At
	}
	return time.Time{}
}

// cloneCheck deep-copies the reference-bearing parts of a check so a value the caller keeps cannot mutate the stored
// judgment or a returned snapshot.
func cloneCheck(c TaskDoneCheck) TaskDoneCheck {
	out := c
	if c.Run != nil {
		run := *c.Run
		out.Run = &run
	}
	if c.ClaimCurrent != nil {
		out.ClaimCurrent = append([]string(nil), c.ClaimCurrent...)
	}
	if c.ClaimEarlier != nil {
		out.ClaimEarlier = append([]string(nil), c.ClaimEarlier...)
	}
	if c.Delivery != nil {
		d := *c.Delivery
		out.Delivery = &d
	}
	if c.DeliveryVerification != nil {
		v := *c.DeliveryVerification
		v.Checks = slices.Clone(c.DeliveryVerification.Checks)
		out.DeliveryVerification = &v
	}
	if c.AutoCheck != nil {
		a := *c.AutoCheck
		if c.AutoCheck.Checks != nil {
			a.Checks = make([]AutoCheckItem, len(c.AutoCheck.Checks))
			for i, item := range c.AutoCheck.Checks {
				cp := item
				if item.Index != nil {
					idx := *item.Index
					cp.Index = &idx
				}
				if item.Artifacts != nil {
					cp.Artifacts = append([]assistantwire.CriterionArtifact(nil), item.Artifacts...)
				}
				a.Checks[i] = cp
			}
		}
		out.AutoCheck = &a
	}
	if c.Unlinked != nil {
		out.Unlinked = append([]UnlinkedPane(nil), c.Unlinked...)
	}
	return out
}

// cloneJudgment copies a judgment and all its reference-bearing fields. The identity pointer is deliberately not
// copied: snapshots keep the stored pointer they were read with.
func cloneJudgment(j *TurnJudged) *TurnJudged {
	if j == nil {
		return nil
	}
	cp := *j
	cp.Check = cloneCheck(j.Check)
	if j.Deferred != nil {
		d := *j.Deferred
		cp.Deferred = &d
	}
	if j.Run != nil {
		run := *j.Run
		cp.Run = &run
	}
	if j.Unlinked != nil {
		cp.Unlinked = append([]UnlinkedPane(nil), j.Unlinked...)
	}
	if j.Outage != nil {
		b := *j.Outage
		cp.Outage = &b
	}
	if j.Paused != nil {
		p := *j.Paused
		cp.Paused = &p
	}
	return &cp
}

// cloneNotice copies a signal and its told time.
func cloneNotice(sig *TurnSignal) *TurnSignal {
	if sig == nil {
		return nil
	}
	cp := *sig
	if sig.Told != nil {
		at := *sig.Told
		cp.Told = &at
	}
	return &cp
}

// cloneTurn copies the reference-bearing fields of a turn value while keeping the stored identity pointers in the
// returned snapshot's private identity fields.
func cloneTurn(e TaskTurn) TaskTurn {
	out := e
	out.Judged = cloneJudgment(e.Judged)
	out.Signal = cloneNotice(e.Signal)
	out.Covered = slices.Clone(e.Covered)
	if e.LoopNoop != nil {
		n := *e.LoopNoop
		out.LoopNoop = &n
	}
	if e.Placeholder != nil {
		p := *e.Placeholder
		out.Placeholder = &p
	}
	out.judgedRef = e.Judged
	out.signalRef = e.Signal
	return out
}

// snapshot returns the turn stored at id as an independent value carrying the stored pointer identities.
func (b *Ledger) snapshot(id string) (TaskTurn, bool) {
	e, ok := b.doc.Turns[id]
	if !ok {
		return TaskTurn{}, false
	}
	return cloneTurn(e), true
}
