package book

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/task/afterwake"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskAgentSettledIn is taskAgentSettled for c, one of task t's current agents (agents, without the superseded ones):
// an agent that reported t done in this round also settles with background commands started before that report that
// only wait, were moved from the foreground or stalled (#16418). A report is tied to the machine and session that sent
// it, so another agent linked to t cannot inherit it.
func TaskAgentSettledIn(t Todo, agents []proto.Session, c proto.Session) bool {
	reportAt, ok := TaskReportedDone(t, c)
	wait := len(agents) == 1 && t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil &&
		t.WaitState.WaitingOn.Valid() && (c.BackgroundWorking || c.State != proto.StateWorking)
	return TaskAgentSettledReported(c, ok && len(agents) > 0, reportAt, wait)
}

// TaskAgentSettledReported is taskAgentSettled; reportedDone/reportAt: c reported its task done in this round at
// reportAt, so background commands left behind from before that report that only wait, were moved from the foreground
// or stalled do not hold it (taskapp.BackgroundLeftOver). A turn that stopped on a person also settles with its background
// work left running (#14899). A structured wait on a single-worker task serves the same purpose.
func TaskAgentSettledReported(c proto.Session, reportedDone bool, reportAt time.Time, reportedWait bool) bool {
	return taskapp.AgentSettled(c, reportedDone, reportAt, reportedWait || StoppedOnPerson(c))
}

// StoppedOnPerson: c's current turn, as its work state has it, ended with a closeout that says it stopped on a person.
// Background work it left running then does not keep that turn from settling: its end is no stretch still going on but
// a wait its task's supervisor or owner must hear of (#14899).
func StoppedOnPerson(c proto.Session) bool {
	w := c.Work
	return w != nil && w.Closeout != nil && !w.TurnAt.IsZero() && agentdelivery.SameTurn(c.UpdatedAt, w.TurnAt) && closeout.WaitsOnPerson(*w.Closeout)
}

func TaskReportedDone(t Todo, c proto.Session) (time.Time, bool) {
	v := t.Supervision
	if v == nil || v.Progress == nil {
		return time.Time{}, false
	}
	return taskapp.TaskReportedDone(t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil,
		true, v.Progress.Kind, v.Progress.At, v.UpdatedAt, v.Progress.Machine, v.Progress.Session, t.ReopenedAt, c)
}

// StageDone reports whether t's strip ends where it stands (stages.StripDone).
func StageDone(t Todo) bool {
	return stages.StripDone(t.DoneAt != nil && !t.Cancelled() && t.StartError == "", t.Stage, t.StageKind, t.PRURL, t.Delivery)
}

func SupersededAgents(t Todo, agents []proto.Session) map[[2]string]bool {
	return taskapp.SupersededAgents(len(t.Agents), func(i int) (string, string, bool, time.Time) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.Active(), a.LinkedAt
	}, agents)
}

func CurrentTaskAgents(agents []proto.Session, gone map[[2]string]bool) []proto.Session {
	return taskapp.CurrentTaskAgents(agents, gone)
}

// RoundOpens lists times of creation, reopening, explicit reviews and owner waits, excluding automatic system reviews.
// A judgment's check or review request opens no round. Storing the judgment in the ledger closes its round (roundClosed).
// Re-asking for a review without a judgment opens no round, as when a park's wait ends without new agent work.
func RoundOpens(t Todo, excludeWaitForWork ...time.Time) []*time.Time {
	opens := []*time.Time{&t.CreatedAt, t.ReopenedAt}
	if v := t.Supervision; v != nil {
		for i := range v.Reviews {
			opens = roundbind.AppendRoundOpen(opens, &v.Reviews[i].At, v.Reviews[i].Verdict, v.Reviews[i].By, v.Reviews[i].Note, v.Reviews[i].OutwardPreviousState, v.Reviews[i].Automatic != nil)
		}
		if v.Waits != nil && (len(excludeWaitForWork) == 0 || !v.Waits.Work.Equal(excludeWaitForWork[0])) {
			opens = append(opens, &v.Waits.At)
		}
	}
	return opens
}

func (t Todo) AutomaticReviewFollowsTurn(endAt time.Time, excludeWaitForWork ...time.Time) bool {
	v := t.Supervision
	if v == nil || roundbind.TurnPredatesRound(endAt, RoundOpens(t, excludeWaitForWork...)...) {
		return false
	}
	stateOf := v.StateOf(t)
	if closing := roundbind.TimeoutIntentFollowsTurn(stateOf, endAt, v.UpdatedAt); closing || len(v.Reviews) == 0 {
		return closing
	}
	r := v.Reviews[len(v.Reviews)-1]
	return roundbind.AutomaticReviewFollowsTurn(stateOf, endAt, r.At, r.Verdict, r.By, r.Note, r.OutwardPreviousState, r.Automatic != nil)
}

// TodoHasActiveAgent reports whether any Agent is currently active on to-do t.
func TodoHasActiveAgent(t Todo) bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.Active() })
}

// TodoObservedPRState finds the latest observed PR status for url on to-do t, matching exact or normalized URLs.
func TodoObservedPRState(t Todo, url string) (stages.TodoPRStatus, bool) {
	if f := PrFacts(t, url); f != nil {
		return *f, true
	}
	want := taskapp.NormalizePRURL(url)
	if want == "" {
		return stages.TodoPRStatus{}, false
	}
	if t.PRStatus != nil && taskapp.NormalizePRURL(t.PRStatus.URL) == want {
		return *t.PRStatus, true
	}
	for _, f := range t.OtherPRs {
		if taskapp.NormalizePRURL(f.URL) == want {
			return f, true
		}
	}
	return stages.TodoPRStatus{}, false
}

func (t Todo) WaitingAfter() bool {
	return afterwake.AfterWait(t.After, t.Phase, t.WaitState)
}

func (t Todo) ParkedAfter() bool {
	p := t.Supervision.Parking()
	if p == nil || p.WaitingOn != ParkExternalEvent || p.Evidence == nil || p.Handoff != nil {
		return false
	}
	e := p.Evidence
	return e.Kind == ParkExternalEvent && e.Deploy == nil && e.InteractionID == "" && e.PREvent == "" &&
		e.Watch == nil && e.WakeOn == nil && e.Reply == nil && e.Contact == nil &&
		afterwake.AfterPark(t.After, e.Target, e.URL)
}

func (t Todo) BusyForAfter() bool {
	return TodoHasActiveAgent(t) && !t.WaitingAfter() && !t.ParkedAfter()
}
