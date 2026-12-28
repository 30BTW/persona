package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

type checkBatch [prompts.AskRecheckSlots]string

type questionChecks struct {
	selectBatch func(context.Context, string, string) prompts.Snapshot
	confirmed   func(context.Context, ScheduleRun) bool
}

func WithQuestionChecks(selectBatch func(context.Context, string, string) prompts.Snapshot, confirmed func(context.Context, ScheduleRun) bool) Option {
	return func(c *Component) {
		c.sourceChecks = questionChecks{selectBatch, confirmed}
	}
}

// CanCheckQuestions is limited to resuming the routine's own conversation.
func (t Task) CanCheckQuestions(machine, session string) bool {
	return t.Enabled && t.Repeat != RepeatOnce && t.SessionID == "" && t.RunMachineID == machine && t.RunSessionID == session &&
		!t.Visitor && t.DMVisitor == "" && t.Owner == nil && t.PageID == "" && t.Space == "" && !t.FreshEachRun
}

// QuestionRound keeps the incremental context from rotating a second batch.
func (c *Component) QuestionRound(ctx context.Context, machine, session string) bool {
	r, ok := c.LiveRound(machine, session, time.Now())
	if !ok || r.runID == "" {
		return false
	}
	t, ok := c.ScheduledTask(ctx, r.Task)
	return ok && t.CanCheckQuestions(machine, session)
}

// QuestionCheckRun binds a saved assessment to the actual scheduled input. An
// interactive turn in the same conversation cannot satisfy a previous run.
func (c *Component) QuestionCheckRun(ctx context.Context, machine, session string) string {
	r, ok := c.LiveRound(machine, session, time.Now())
	if !ok || r.runID == "" {
		return ""
	}
	items, ok := c.host.LastTurnItems(ctx, machine, session)
	if ok && runInput(items) == r.runID {
		return r.runID
	}
	return ""
}

// Send the IDs in the task input itself. The node can omit identical context
// sections on consecutive turns; the watcher must verify exactly what we sent.
func (c *Component) attachQuestionChecks(ctx context.Context, t Task, params map[string]any) checkBatch {
	if c.sourceChecks.selectBatch == nil || !t.CanCheckQuestions(t.RunMachineID, t.RunSessionID) {
		return checkBatch{}
	}
	s := c.sourceChecks.selectBatch(ctx, t.RunMachineID, t.RunSessionID)
	ids := append(s.AskChecks(), s.RoutineChecks()...)
	if len(ids) > 0 {
		params["text"] = params["text"].(string) + "\n\n" + s.RenderQuestionChecks()
	}
	var batch checkBatch
	copy(batch[:], ids)
	return batch
}

func (c *Component) questionCheckFailure(ctx context.Context, run ScheduleRun) string {
	if run.QuestionChecks == (checkBatch{}) || c.sourceChecks.confirmed != nil && c.sourceChecks.confirmed(ctx, run) {
		return ""
	}
	return i18n.T(c.lang(ctx), "assistant-schedule.question_checks_missing")
}
