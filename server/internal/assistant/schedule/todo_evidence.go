package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Scheduled check protocol markers (the root supervision queue keeps the same wire values).
const (
	checkReportNoProgress = "no_progress"
	checkReportError      = "error"
	progressKindReport    = "progress"
	whyOwnerPriority      = "priority"
	nextActorExternal     = "external"
	reviewNeedsUser       = "needs_user"
)

// TaskOrigin is the origin fact for one conversation the scheduled evidence reads.
type TaskOrigin interface {
	Machine() string
	IsTask() bool
	Ref() string
}

// scheduledCheckSignal is the internal builder for the narrow signal the root queue receives. It stays unexported:
// the port method takes the individual values so no exported record is added.
type scheduledCheckSignal struct {
	todoID, report, key, detail, machine, session string
	at                                            time.Time
	minutes                                       int64
}

// validateScheduleTodo checks todo_id on a scheduled script/tool call: the named to-do must be open and the calling
// conversation must supervise it.
func (c *Component) validateScheduleTodo(ctx context.Context, self string, id *string) error {
	if id == nil || strings.TrimSpace(*id) == "" {
		return nil
	}
	if self == "" {
		return errors.New("a supervising conversation is required for todo_id")
	}
	*id = strings.TrimSpace(*id)
	if err := c.todoBook.EnsureScheduledTodos(ctx); err != nil {
		return err
	}
	t, ok := c.todoBook.ScheduledTodo(*id)
	if !ok || !scheduledTodoOpen(t) {
		return errors.New("todo_id must name an open, supervised to-do")
	}
	if !c.todoBook.CanSuperviseScheduledTodo(ctx, self, t.ID()) {
		return errors.New("this conversation does not supervise todo_id")
	}
	return nil
}

func scheduledTodoOpen(t ScheduledTodo) bool {
	if t.DoneAt() != nil || t.CancelledAt() != nil || t.Supervision() == nil {
		return false
	}
	for _, step := range t.Lineage() {
		if step.TodoID() == t.ID() && step.SupersededBy() != "" {
			return false
		}
	}
	return true
}

func (c *Component) scheduledTodoSnapshot(ctx context.Context, task Task, run ScheduleRun) (ScheduleTodoSnapshot, bool) {
	// Read before the turns are: a call made while they are read is in them, or comes after this time.
	out := ScheduleTodoSnapshot{Answers: map[string]string{}, Criteria: map[string]string{}, At: c.scheduleNow().UTC()}
	if err := c.todoBook.EnsureScheduledTodos(ctx); err != nil {
		out.Unknown, out.GlobalUnknown = true, true
		return out, true
	}
	t, ok := c.todoBook.ScheduledTodo(task.TodoID)
	if !ok || !scheduledTodoOpen(t) {
		return out, false
	}
	sv := t.Supervision()
	out.Waiting = t.WaitingKind() // a keep_waiting schedule's hold needs an external wait (stall_policy)
	for _, cr := range sv.Criteria() {
		out.Criteria[cr.Criterion()] = cr.State()
	}
	if p := sv.Progress(); p != nil && p.Kind() == progressKindReport {
		out.Report = EvidenceHash([]any{p.Text(), p.Detail(), p.Step(), p.Steps()})
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	opened, read := c.todoBook.TaskOrigins(ctx)
	agents := t.Agents()
	if len(agents) > 0 && !read {
		out.Unknown, out.GlobalUnknown = true, true
		out.Unreadable = map[string]bool{}
		for _, a := range agents {
			out.Unreadable[EvidenceHash([2]string{a.MachineID(), a.SessionID()})] = true
		}
		return out, true
	}
	for _, a := range agents {
		if a.ReleasedAt() != nil || a.DismissedAt() != nil ||
			a.MachineID() == run.MachineID && a.SessionID() == run.SessionID ||
			a.MachineID() == task.MachineID && a.SessionID() == task.SessionID ||
			a.MachineID() == task.RunMachineID && a.SessionID() == task.RunSessionID {
			continue
		}
		if o, known := opened[a.SessionID()]; known && o != nil &&
			o.Machine() == a.MachineID() && o.IsTask() && o.Ref() == task.ID {
			continue // Origin ownership outlives rotation, bounded run history and manager restarts.
		}
		items, read := c.host.LastTurnItems(ctx, a.MachineID(), a.SessionID())
		key := EvidenceHash([2]string{a.MachineID(), a.SessionID()})
		if !read {
			out.Unknown = true
			if out.Unreadable == nil {
				out.Unreadable = map[string]bool{}
			}
			out.Unreadable[key] = true
			continue
		}
		_, answer := turnread.Exchange(items)
		if answer != "" && !ApiErrorText(answer) {
			// Hash the pair, not a NUL-delimited string that JSONB cannot store.
			out.Answers[key] = EvidenceHash(answer)
		}
		if calls := ScheduleCalls(items); len(calls) > 0 {
			if out.Seen == nil {
				out.Seen, out.Calls = map[string][]ScheduleToolCall{}, map[string][]string{}
			}
			out.Seen[key], out.Calls[key] = calls, ScheduleCallKeys(calls)
		}
	}
	return out, true
}

// raiseScheduledTodo raises task's linked to-do after run's no-progress result: its supervisor hears the check's
// signal once, and a second no-progress run that waited long enough asks the owner to decide (task_review). It is
// task's progress with what it marked (signaled, escalated); false when the to-do is no longer open.
func (c *Component) raiseScheduledTodo(ctx context.Context, task Task, run ScheduleRun, result ScheduleTodoAssessment) (ScheduleTodoProgress, bool) {
	t, ok := c.todoBook.ScheduledTodo(task.TodoID)
	if !ok || !scheduledTodoOpen(t) {
		return ScheduleTodoProgress{}, false
	}
	progress := *task.TodoProgress
	if result.NoProgress >= 2 && progress.EscalationRun == "" {
		progress.EscalationRun = run.ID // replay a completed assessment from an older hub
	}
	lang := c.lang(ctx)
	detail := i18n.T(lang, "assistant-schedule.todo_stalled", i18n.Args{
		"name": task.LabelIn(lang), "count": result.NoProgress, "reason": result.Reason,
	})
	// How long nothing new came: from the streak's baseline to this run's own read of the evidence. A run sent while
	// the one before it was still being read (each in a new chat) starts before that baseline was read.
	quiet := progress.Quiet(run.At)
	if !progress.Signaled {
		// The hub's check, about the task's Agent: its computer and session, not those of the conversation the run
		// went to, and never worded as the Agent's own report (#11587).
		g := scheduledCheckSignal{
			todoID: t.ID(), report: checkReportNoProgress, key: run.ID, at: run.At,
			detail: detail + "\n" + run.ID, minutes: int64(quiet.Minutes()),
		}
		if m, sid := c.todoBook.ScheduledTodoAgent(t.ID()); sid != "" {
			g.machine, g.session = m, sid
		}
		c.todoBook.SignalScheduledCheck(g.todoID, g.report, g.key, g.detail, g.at, g.minutes, g.machine, g.session)
		progress.Signaled = true
	}
	// A committed review is the outcome; its marker may still need saving after a partial write or restart.
	sv := t.Supervision()
	reviews := sv.Reviews()
	if n := len(reviews); result.NoProgress >= 2 && sv.State() == reviewNeedsUser && n > 0 {
		review := reviews[n-1]
		if review.Verdict() == reviewNeedsUser && strings.HasSuffix(review.Note(), "\n"+progress.EscalationRun) {
			if review.By() == "" {
				err := c.todoBook.BackfillScheduledReview(ctx, t.ID(), review.At(), review.Note(), review.Verdict())
				progress.Escalated = err == nil
				if err != nil {
					c.host.Logf("task %s: backfill scheduled check review: %v", t.ID(), err)
				}
			}
		}
	}
	// Never overwrite another question already waiting for the owner, and ask only once the task went without progress
	// for as long as the no_progress signal waits (askAfter): two short windows are no reason on a long task.
	// Nor while its supervisor holds it on something external under autonomous: the review would end that wait.
	policy := c.todoBook.SavedPermissionPolicy(ctx)
	due := quiet > 0 && quiet >= c.askAfter(t) &&
		!autonomy.StallStaysWithSupervisor(policy, task.StallPolicy, progress.Snapshot.Waiting) &&
		!autonomy.ParkedStallStaysWithSupervisor(policy, parkedExternally(t, time.Now()))
	if result.NoProgress >= 2 && due && !progress.Escalated && sv.State() != reviewNeedsUser {
		change := i18n.T(lang, "assistant-schedule.todo_change")
		wait := i18n.T(lang, "assistant-schedule.todo_wait")
		args, _ := json.Marshal(map[string]any{
			"todo_id": t.ID(), "verdict": reviewNeedsUser, "why_owner": whyOwnerPriority,
			"note":           detail + "\n" + progress.EscalationRun,
			"reason":         i18n.T(lang, "assistant-schedule.todo_decide", i18n.Args{"reason": result.Reason}),
			"prior_decision": i18n.T(lang, "assistant-decision_brief.none_recorded"),
			"new_context":    detail,
			"recommend":      change, "cost_of_waiting": i18n.T(lang, "assistant-schedule.todo_wait_cost"),
			"options": []map[string]string{
				{"label": change, "leads_to": i18n.T(lang, "assistant-schedule.todo_change_result")},
				{"label": wait, "leads_to": i18n.T(lang, "assistant-schedule.todo_wait_result")},
			},
			// Revisit the decision, never silently change the owner's approved strategy.
			"deadline": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), "reversible": false,
		})
		supervisor := c.todoBook.ResolveScheduledTodoSupervisor(ctx, t.ID())
		// Marked as the check's: the owner's answer goes to the supervisor, not the Agent at work (checkDecided). A new
		// no-progress streak is a new round, so its decision is raised even when it reads like the last one.
		checkCtx := decisionbrief.WithScheduledCheck(ctx, task.ID, progress.EscalationRun)
		if err := c.todoBook.RaiseScheduledDecision(checkCtx, supervisor, args); err != nil {
			c.host.Logf("task %s: no-progress decision: %v", task.ID, err)
		} else {
			progress.Escalated = true
		}
	}
	return progress, true
}

// parkedExternally: t's supervisor parked it until a time still ahead, and the next step is neither the owner's nor
// the Agent's. A quiet to-do is then as expected; when the time comes parked_due hands it back to the supervisor.
func parkedExternally(t ScheduledTodo, now time.Time) bool {
	p := t.Supervision().Parking()
	return p != nil && p.NextActor() == nextActorExternal && p.InteractionID() == "" &&
		now.Before(p.Until()) && t.WaitingKind() != db.WaitingKindOwnerDecision && t.WaitingKind() != db.WaitingKindOwnerAction
}

// signalScheduledTodoSaveFailed tells task's linked to-do's supervision that run's progress could not be saved
// (detail says why).
func (c *Component) signalScheduledTodoSaveFailed(task Task, run ScheduleRun, detail string) {
	// A failed write must reach supervision; a committed assessment keeps its evidence and count. It is the hub's
	// check that failed, about the task's Agent, not the conversation the run went to (#11587).
	g := scheduledCheckSignal{
		todoID: task.TodoID, report: checkReportError, key: run.ID + ":progress_error",
		at: run.At, detail: detail + "\n" + run.ID,
	}
	if _, ok := c.todoBook.ScheduledTodo(task.TodoID); ok {
		if m, sid := c.todoBook.ScheduledTodoAgent(task.TodoID); sid != "" {
			g.machine, g.session = m, sid
		}
	}
	c.todoBook.SignalScheduledCheck(g.todoID, g.report, g.key, g.detail, g.at, g.minutes, g.machine, g.session)
}

// askAfter is how long a linked to-do may go without progress before its check asks the owner: the floor the
// no_progress signal uses (supervisepure.SpinAfter: at least 30 minutes, or 1.5× what the task should take), so a long
// task is not raised to the owner after two short windows. Its supervisor hears of the first no-progress run either way.
func (c *Component) askAfter(t ScheduledTodo) time.Duration {
	if override := c.todoBook.ScheduledAskAfterOverride(); override > 0 {
		return override
	}
	expect := 0
	if sv := t.Supervision(); sv != nil {
		expect = sv.ExpectMinutes()
	}
	return supervisepure.SpinAfter(expect)
}
