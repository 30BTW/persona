package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
)

// oneOffRetryWait is the durable payload of a one-off task's single confirmed-not-started retry
// (oneOffNotStarted). The failed run is kept so RetryStillDue can apply the same cancellation rules as the
// in-memory retry it replaces.
type oneOffRetryWait struct {
	Run ScheduleRun `json:"run"`
}

// scheduleOneOffNotStartedRetry keeps oneOffNotStarted's single automatic retry. With a store it is persisted as a
// DelayedOneOffRetry wait so a manager restart does not lose the one-off follow-up's only second chance; without a
// store (unit tests or store-less runs) it keeps the original in-memory delayed goroutine.
func (c *Component) scheduleOneOffNotStartedRetry(t Task, run ScheduleRun, delay time.Duration) {
	if c.host.Store() == nil {
		go c.runOneOffNotStartedRetryMemory(t, run, delay)
		return
	}
	w := DelayedWait{
		ID:     "oneoff_" + randomHex(12),
		Kind:   DelayedOneOffRetry,
		At:     time.Now().Add(delay).UTC(),
		OneOff: &oneOffRetryWait{Run: run},
	}
	if err := c.PersistOneOffRetry(context.Background(), w); err != nil {
		c.host.Logf("persist one-off retry %s: %v; using in-memory retry", t.ID, err)
		go c.runOneOffNotStartedRetryMemory(t, run, delay)
		return
	}
	go c.RunOneOffRetry(c.host.RunCtx(), w)
}

// PersistOneOffRetry appends the one-off retry wait unless its id already exists.
func (c *Component) PersistOneOffRetry(ctx context.Context, w DelayedWait) error {
	return c.UpdateDelayedWaits(ctx, func(doc *DelayedWaitDoc) (bool, error) {
		for _, existing := range doc.Waits {
			if existing.ID == w.ID {
				return false, nil
			}
		}
		doc.Waits = append(doc.Waits, w)
		return true, nil
	})
}

// runOneOffNotStartedRetryMemory is the pre-durability behavior for store-less runs and persistence failures.
func (c *Component) runOneOffNotStartedRetryMemory(t Task, run ScheduleRun, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	<-timer.C
	cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cur, ok := c.RetryStillDue(cctx, t.ID, run)
	cancel()
	if !ok || c.host.IsStopping() {
		return
	}
	c.sched.startInflight()
	defer c.sched.endInflight()
	if _, err := c.RunTask(cur, time.Now(), time.Now(), false, true); err != nil {
		c.host.Logf("task %s retry: %v", t.ID, err)
	}
}

// RunOneOffRetry waits the persisted deadline, claims the wait, re-validates that the retry is still due, and runs
// the single retried RunTask. The wait is removed afterwards; a crash mid-retry is recovered by
// RestoreDelayedWaits (the claimed wait is released and re-run, and RetryStillDue suppresses a duplicate once the
// retried run is in history).
func (c *Component) RunOneOffRetry(ctx context.Context, w DelayedWait) {
	if w.OneOff == nil {
		return
	}
	if !scheduledrun.WaitForDeadline(ctx, w.At) {
		return
	}
	if ctx.Err() != nil || c.host.IsStopping() {
		return
	}
	token := randomHex(16)
	claimed, ok, err := c.ClaimDelayedWait(ctx, w.ID, token, time.Now())
	if err != nil {
		c.host.Logf("claim one-off retry %s: %v", w.ID, err)
		return
	}
	if !ok {
		return
	}
	failed := claimed.OneOff.Run
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	cur, due := c.RetryStillDue(cctx, failed.RefID, failed)
	cancel()
	if !due {
		if err := c.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			c.host.Logf("cancel one-off retry %s: %v", claimed.ID, err)
		}
		return
	}
	c.sched.startInflight()
	defer c.sched.endInflight()
	if _, err := c.RunTask(cur, time.Now(), time.Now(), false, true); err != nil {
		c.host.Logf("task %s retry: %v", failed.RefID, err)
	}
	if err := c.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
		c.host.Logf("finish one-off retry %s: %v", claimed.ID, err)
	}
}
