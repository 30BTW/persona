package schedule

import (
	"cmp"
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A scheduled run waits for the main conversation to be ready (docs/assistant/onboarding.md 4.4 "Scheduled tasks"). A new hub has the
// weekday morning briefing on, and with no computer yet (or one asleep, Claude Code missing or signed out, a key that is wrong)
// every run failed and pushed "Scheduled task failed". Now a due run first looks at the readiness (no probe: nothing is spent,
// the node's two questions are cached): when what the run needs is not there, it is skipped and recorded as such,
// and nothing is pushed. The first run once it is ready again goes as usual, and the main conversation gets one line
// saying the tasks run again (a feed item of kind notice, written before that run is sent).
//
// Only what the run needs counts: a follow-up going into a conversation on another computer does not wait on the
// assistant's computer, and a task on a launcher of its own does not wait on the main conversation's Claude Code or
// model. "Run now" in the app is not held back: the user asked for it and sees what goes wrong. Nor is a one-off (a
// reminder, a follow-up the assistant set for itself): it is turned off once due, so a skip would lose it; it goes as
// before, and a failure is pushed and retried once.
//
// The wait is marked (and the notice written) only for a step the user has to set up or fix: a computer that is just
// asleep or offline skips the run too, but its waking is not news, and the notice would say something untrue.

// ErrNotReady: the run was skipped because the computer or the model is not set up yet.
var ErrNotReady = i18n.Err("assistant-schedule.not_ready_skipped")

// taskTarget is where the run of t would go: the machine and launcher, and whether it starts or continues the task's
// own conversation on the assistant's machine (own) rather than going into the conversation it came from.
func (c *Component) taskTarget(ctx context.Context, t Task, mainLauncher string) (machine, launcher string, own bool) {
	if t.ContinuesSource() {
		if _, ok := c.host.Device(ctx, t.MachineID); ok {
			launcher = mainLauncher // a conversation that does not say runs on the main conversation's (readinessModel)
			if sess, ok := c.host.Session(ctx, t.MachineID, t.SessionID); ok && sess.Launcher != "" {
				launcher = sess.Launcher
			}
			return t.MachineID, launcher, false
		}
	}
	launcher, machine = mainLauncher, c.TaskMachine(ctx, t)
	if b, err := c.TaskBinding(ctx, t, machine); err == nil {
		launcher = strings.TrimPrefix(b.Provider, "launcher.")
	}
	return machine, launcher, true
}

// readyFor reports whether the run of t can go by the readiness r: false, with the step, when a step that keeps the
// main conversation from answering is one the run needs too. A step of Claude Code or the model is of its launcher:
// the main conversation's next turn's, which is its kept pick's when that is on another launcher than Main chat's
// (readinessTurnLauncher), and a run on another launcher does not wait on it.
func (c *Component) readyFor(ctx context.Context, t Task, r readiness.Readiness) (bool, readiness.ReadinessStep) {
	if r.Mode == readiness.ReadinessFull {
		return true, readiness.ReadinessStep{}
	}
	machine, launcher, own := c.taskTarget(ctx, t, r.Launcher)
	onMain := r.Machine != nil && machine == r.Machine.ID
	for _, st := range r.Steps {
		if st.ID == readiness.StepFirstMessage || !readiness.Blocks(st) {
			continue
		}
		switch {
		case st.ID == readiness.StepComputer && (own && t.ExecutionMachineID == "" || onMain):
			return false, st // with no computer at all the task's own conversation has nowhere to start
		case st.ID != readiness.StepComputer && onMain && launcher == cmp.Or(st.Launcher, r.Launcher):
			return false, st
		}
	}
	return true, readiness.ReadinessStep{}
}

// transientStep: a step that blocks for now but is not something to set up or fix (the computer asleep or offline).
func transientStep(st readiness.ReadinessStep) bool {
	return st.ID == readiness.StepComputer && st.Code == readiness.CodeNodeUnreachable
}

// gateRun is what a scheduled (not manual) run checks before it is sent: an error (ErrNotReady) when it is to be
// skipped. Ready again after a skip, it writes the one-line notice into the main conversation first.
func (c *Component) gateRun(ctx context.Context, t Task) error {
	r := c.readyGate.ReadinessAssess(ctx, false, readiness.WaitGet)
	if ok, st := c.readyFor(ctx, t, r); !ok {
		if !transientStep(st) {
			c.readyGate.RoutinesWaiting(ctx, true)
		}
		return ErrNotReady
	}
	if r.Mode == readiness.ReadinessFull && c.readyGate.RoutinesWaiting(ctx, false) {
		c.noteReady(ctx, t)
	}
	return nil
}

// noteReady writes the notice that the scheduled tasks run again into the main conversation (none: nothing).
func (c *Component) noteReady(ctx context.Context, t Task) {
	main := c.readyGate.MainConversationID(ctx)
	if main == "" {
		return
	}
	l := c.lang(ctx)
	text := i18n.T(l, "assistant-schedule.ready_again", i18n.Args{"name": t.LabelIn(l)})
	if c.readyGate.SpaceRedacts(ctx, t.Space) { // the main conversation does not name a task of a space that redacts either (redactedNotice)
		text = i18n.T(l, "assistant-schedule.ready_again_unnamed")
	}
	if err := c.readyGate.AppendFeedNotice(ctx, main, text); err != nil {
		c.host.Logf("assistant: ready notice: %v", err)
	}
}
