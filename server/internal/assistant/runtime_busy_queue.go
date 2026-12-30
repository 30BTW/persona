package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/runtimebusy"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// A retryable refusal with no delivery keeps the task open. The admission
// loop retries once per sweep until the configured wait budget expires.
const (
	runtimeBusyQueueKey       = "assistant-tasks.runtime_busy_queued"
	runtimeBusyRetryInterval  = time.Minute
	runtimeBusyMaxWaitDefault = time.Hour
)

func runtimeBusyRefused(err error) bool {
	_, ok := runtimebusy.Refusal(err)
	return ok
}

// runtimeBusyWaitKey reports whether a queue record waits for room in a runtime: refused by the runtime itself
// (runtimeBusyQueueKey) or held back by the gate because the runtime reported its pool full
// (admissionRuntimePoolFullKey). Both share one stretch and the runtime_busy_max_wait_minutes budget.
func runtimeBusyWaitKey(key string) bool {
	return key == runtimeBusyQueueKey || key == admissionRuntimePoolFullKey
}

// runtimeBusyExpired reports whether q waited for a busy runtime past its budget. Every path that can start a queued
// task checks it, the request gate's included, since the generic bounds (queueExpired) leave this wait out.
func (s *Service) runtimeBusyExpired(ctx context.Context, q *TaskQueue, now time.Time) bool {
	return q != nil && runtimeBusyWaitKey(q.Key) && now.Sub(q.QueuedAt) >= s.runtimeBusyMaxWait(ctx)
}

// runtimeBusyMaxWait is the longest a task waits for a busy runtime before its start fails.
func (s *Service) runtimeBusyMaxWait(ctx context.Context) time.Duration {
	return runtimeBusyMaxWaitOf(s.admissionSettings(ctx))
}

func runtimeBusyMaxWaitOf(cfg AdmissionSettings) time.Duration {
	if cfg.RuntimeBusyMaxWaitMinutes != nil && *cfg.RuntimeBusyMaxWaitMinutes > 0 {
		return time.Duration(*cfg.RuntimeBusyMaxWaitMinutes) * time.Minute
	}
	return runtimeBusyMaxWaitDefault
}

// runtimeBusyQueueEntry is the queue record for a busy refusal at now. A stretch already waiting on a busy runtime
// keeps its start, so the wait budget counts from the first refusal; any other earlier wait starts a new stretch.
func runtimeBusyQueueEntry(now time.Time, reason string, retry bool, before *TaskQueue) TaskQueue {
	q := TaskQueue{Reason: reason, Key: runtimeBusyQueueKey, Attempt: 1, QueuedAt: now,
		NextAt: now.Add(runtimeBusyRetryInterval), Retry: retry}
	if before != nil && runtimeBusyWaitKey(before.Key) {
		q.QueuedAt, q.Attempt, q.Retry = before.QueuedAt, before.Attempt+1, before.Retry
	}
	return q
}

// queueRuntimeBusy parks a task whose start a busy runtime refused instead of failing it. Nothing ran on the computer
// (delivered "none"), and the admission claim the start held is released in runPlanTaskStart's defer, so the waiting
// task holds no slot.
func (s *Service) queueRuntimeBusy(planID string, i int, t PlanTask, err error, retry bool) {
	ctx, cancel := context.WithTimeout(context.Background(), taskFailTimeout)
	defer cancel()
	code, _ := runtimebusy.Refusal(err)
	now := time.Now().UTC()
	reason := startfailure.RuntimeBusyReason(s.lang(ctx), t.Machine, code, runtimeBusyQueueKey, s.runtimeBusyMaxWait(ctx))
	var q TaskQueue
	if perr := taskapp.SettleAdmission(ctx, s.runCtx(), t.ordinaryAdmissionClaim(), taskFailTimeout, errPlanNotFound, s.logf, func(write context.Context) error {
		todo, ok := s.todoNow(t.TodoID)
		return s.patchPlanTask(write, planID, i, func(pt *PlanTask) {
			if pt.TodoID != t.TodoID || t.ordinaryAdmissionClaim() && !sameStartSettlement(*pt, t) {
				return
			}
			if !ok || todo.DoneAt != nil || todo.Cancelled() {
				pt.Queue = nil
				return
			}
			if pt.startAttempt == nil { // A definite refusal never started a session.
				pt.StartOpID = ""
			}
			q = runtimeBusyQueueEntry(now, reason, retry, pt.Queue)
			pt.run = t.run
			pt.Queue = &q
			pt.Placement = queuedPlacement(t, &q)
			pt.Error, pt.ErrorCode, pt.ErrorArgs = "", "", nil
		})
	}); perr != nil {
		s.logf("task %s: runtime busy queue: persist: %v", t.TodoID, perr)
		return
	}
	if q.Attempt == 0 {
		return // the plan no longer holds this task
	}
	s.logf("task %s: runtime on %s refused the start as busy (%s); queued, attempt %d, waiting since %s",
		t.TodoID, t.Machine, code, q.Attempt, q.QueuedAt.Format(time.RFC3339))
}
