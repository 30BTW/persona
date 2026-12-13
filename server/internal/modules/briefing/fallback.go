package briefing

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// StartReport keeps a Report's ordinary model input unchanged (north-star lines only), while retaining the full fixed
// snapshot for a possible model-failure fallback. Sent attaches it without a normal feed item, Claim and Push ignore it
// on success, so a successful Report has exactly its old card/feed/push behavior.
func (r *runner) StartReport(ctx context.Context, task modapi.BriefTaskInfo, now time.Time) string {
	run := r.ofTask(task.ID)
	if run == nil || !run.FallbackOnly || !run.Facts.At.Equal(now) {
		run = &modapi.BriefRun{Facts: r.FactsAt(ctx, now, task.ID), Label: task.Label, FallbackLabel: task.FallbackLabel, FallbackOnly: true}
		run.Facts.Contributions = task.Contributions
		r.SetTaskRun(task.ID, run)
	}
	if !run.Facts.NorthStar.HasStore || r.prompts == nil {
		return ""
	}
	return r.prompts.RenderNorthStarFacts(run.Facts.NorthStarLines)
}

// IsFailure says this scheduled turn has full fixed facts whose model answer failed. Its ordinary error mirror and
// finished push are suppressed; watchScheduledRun sends the one durable fallback instead.
func (r *runner) IsFailure(session, asked string, cut bool) bool {
	if !cut || r.of(session) == nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(r.stripContext(asked)), "⏰")
}

// Fallback is the one notification path for a failed Facts/Report turn. Retry failures and a new hub on the same store
// see the same routine+due receipt. A later successful retry still uses briefMirror/briefPush normally and does not
// retract this card.
func (r *runner) Fallback(ctx context.Context, scheduled modapi.BriefScheduleRun, task modapi.BriefTaskInfo, device modapi.BriefDevice) {
	r.fallbackRun(ctx, scheduled, task, device, r.book.forOccurrence(scheduled), true)
}

// fallbackRun delivers one retained snapshot. A started turn finds it by session; a run that failed before its
// conversation started passes the by-task snapshot directly. Both consume the same routine+due receipt.
func (r *runner) fallbackRun(ctx context.Context, scheduled modapi.BriefScheduleRun, task modapi.BriefTaskInfo, device modapi.BriefDevice, run *modapi.BriefRun, started bool) {
	if !task.Facts && !task.Report {
		return
	}
	if run == nil {
		r.logf("task %s: model failed but its briefing facts are no longer available", task.ID)
		return
	}
	if r.delivery.claim == nil || !r.delivery.claim(ctx, FallbackKey(scheduled.RefID, scheduled.Due)) {
		return
	}
	label := task.FallbackLabel
	if label == "" {
		label = run.FallbackLabel
	}
	if label == "" {
		label = run.Label
	}
	header := ""
	if r.prompts != nil {
		header = r.prompts.Translate(run.Facts.Lang, "assistant-briefing.fallback_header", nil)
	}
	id := FallbackID(scheduled.RefID, scheduled.Due)

	prefix := "feed_brief_fallback_"
	if started && !run.FallbackOnly {
		prefix = "feed_brief_run_"
	}
	r.writeFeed(ctx, scheduled, label, header, run.Facts, prefix)

	if r.delivery.fallback != nil {
		r.delivery.fallback(ctx, modapi.BriefFallbackSend{
			Run:    scheduled,
			Task:   task,
			Device: device,
			Label:  label,
			Header: header,
			ID:     id,
			Facts:  run.Facts,
		})
	}
}

// NotStarted covers model resolution and conversation-start failures, where no watcher exists. The fixed facts go to
// the task's conversation, or main when this run intended to create one. A Facts/Report retry keeps the original due;
// ordinary tasks never enter this path and retain oneOffNotStarted's old failure notification and retry behavior.
func (r *runner) NotStarted(ctx context.Context, task modapi.BriefTaskInfo, failed modapi.BriefScheduleRun, retry bool) {
	scheduled := failed
	if r.schedule != nil {
		if sid, mid, mname, ok := r.schedule.ResolveFallbackTarget(ctx, task, failed); ok {
			scheduled.SessionID = sid
			scheduled.MachineID = mid
			r.fallbackRun(ctx, scheduled, task, modapi.BriefDevice{ID: mid, Name: mname}, r.ofTask(task.ID), false)
		} else {
			r.logf("task %s: model failed before a conversation started and no device can deliver its briefing facts", task.ID)
		}
	}
	if !retry || failed.Retried || failed.Manual || r.schedule == nil {
		return
	}
	r.schedule.RetryNotStarted(task.ID, failed)
}
