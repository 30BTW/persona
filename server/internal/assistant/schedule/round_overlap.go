package schedule

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
)

// NoteRoundOverlap records a scheduled round as skipped when its task_plan was refused because a to-do of the same
// schedule's earlier round still covers the work (#20861's overlap rules): the round started, so its run said "ok",
// and only the round's own conversation saw the refusal. The schedule's history now says the round was skipped and
// why, as a run skipped for a busy conversation does (errTaskBusy). Any other refusal, and a round of another
// schedule, leaves the run as it is.
func (c *Component) NoteRoundOverlap(ctx context.Context, machine, session string, err error) {
	todoID, overlap := c.conversationWaits.DispatchOverlapTodo(err)
	if !overlap || todoID == "" {
		return
	}
	round, ok := c.ScheduledRoundOf(ctx, machine, session)
	if !ok {
		return
	}
	todo, ok := c.todoBook.ScheduledTodo(todoID)
	if !ok || todo.Origin() == "" || todo.Origin() == session {
		return
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return
	}
	var current ScheduleRun
	var found, earlier bool
	for i := len(sc.Runs) - 1; i >= 0; i-- {
		r := sc.Runs[i]
		if r.RefID != round.ID {
			continue
		}
		if r.SessionID == session && !found {
			current, found = r, true
		}
		if r.SessionID == todo.Origin() {
			earlier = true
		}
	}
	sc.Mu.Unlock()
	if !found || !earlier || current.Status != RunOK {
		return
	}
	c.UpdateRun(current, RunSkipped, i18n.Err("assistant-schedule.previous_round_task_running", i18n.Args{"title": todo.Title()}).Error())
}
