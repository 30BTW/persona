package schedule

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type Briefing interface {
	Prepare(ctx context.Context, task *Task, at time.Time, skipIfQuiet func() bool) (skipped bool)
	BooksQuiet(since time.Time) bool
	SourcesQuiet(ctx context.Context, at time.Time) bool
	AgentsQuiet(ctx context.Context, machine string, at time.Time) bool
	Sent(run ScheduleRun, task Task)
	Reached(session string)
	NotStarted(ctx context.Context, task Task, run ScheduleRun, retry bool)
	Fallback(ctx context.Context, run ScheduleRun, task Task, device assistantwire.Device)
}

func NewWithBriefing(host Host, briefing Briefing) *Component {
	return &Component{host: host, briefing: briefing}
}

func (c *Component) prepareRoutineFacts(ctx context.Context, task *Task, skip func() bool) bool {
	return c.briefing != nil && (task.Facts || task.Report) && c.briefing.Prepare(ctx, task, time.Now(), skip)
}

// MorningFactsDue says whether the morning routine with facts on is enabled, daily, has a valid HH:MM time and
// runs on weekday (1 = Monday … 7 = Sunday).
func (c *Component) MorningFactsDue(ctx context.Context, weekday int) bool {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.ID == "morning" && t.Enabled && t.Repeat == RepeatDaily && t.Facts && Hhmm.MatchString(t.Time) &&
			(len(t.Weekdays) == 0 || slices.Contains(t.Weekdays, weekday)) {
			return true
		}
	}
	return false
}

// ClaimFallbackReceipt persists the receipt before any channel is asked to send.
func (c *Component) ClaimFallbackReceipt(ctx context.Context, key string) bool {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.Mu.Unlock()
	if _, ok := sc.BriefFallbacks[key]; ok {
		return false
	}
	now := time.Now().UTC()
	next := maps.Clone(sc.BriefFallbacks)
	if next == nil {
		next = map[string]time.Time{}
	}
	next[key] = now
	if st := c.host.Store(); st != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if cas, ok := st.(settingRevisionCAS); ok {
			cur := next
			for range maxSettingCASAttempts {
				newRev, saved, err := cas.CompareSettingRevision(wctx, BriefFallbacksKey, sc.FallbacksRev, cur)
				if err != nil {
					c.host.ObserveStoreWriteErr(err)
					c.host.Logf("briefing fallback receipt %s: %v", key, err)
					return false
				}
				if saved {
					sc.FallbacksRev = newRev
					sc.BriefFallbacks = cur
					return true
				}
				var fresh map[string]time.Time
				freshRev, _, err := cas.SettingWithRevision(wctx, BriefFallbacksKey, &fresh)
				if err != nil {
					c.host.Logf("reload briefing fallback receipts after conflict: %v", err)
					return false
				}
				if fresh == nil {
					fresh = map[string]time.Time{}
				}
				sc.FallbacksRev = freshRev
				if _, exists := fresh[key]; exists {
					sc.BriefFallbacks = fresh
					return false
				}
				cur = maps.Clone(fresh)
				cur[key] = now
			}
			c.host.Logf("briefing fallback receipt %s: %v", key, ErrScheduleCASConflict)
			return false
		}
		if err := st.PutSetting(wctx, BriefFallbacksKey, next); err != nil {
			c.host.ObserveStoreWriteErr(err)
			c.host.Logf("briefing fallback receipt %s: %v", key, err)
			return false
		}
	}
	sc.BriefFallbacks = next
	return true
}

// RetryNotStarted schedules the automatic one-shot retry for a failed Facts/Report routine start.
func (c *Component) RetryNotStarted(taskID string, failed modapi.BriefScheduleRun) {
	delay := RunRetryDelay
	if custom := c.host.RunRetry(); custom > 0 {
		delay = custom
	}
	run := ScheduleRun{
		ID: failed.ID, RefID: failed.RefID, SessionID: failed.SessionID, MachineID: failed.MachineID,
		Due: failed.Due, Retried: failed.Retried, Manual: failed.Manual,
	}
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C
		rctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cur, ok := c.RetryStillDue(rctx, taskID, run)
		cancel()
		if !ok {
			return
		}
		if _, err := c.RunTask(cur, failed.Due, time.Now(), false, true); err != nil {
			c.host.Logf("task %s briefing retry: %v", taskID, err)
		}
	}()
}

// TaskSpace returns the space of scheduled task id ("" for main) and whether the task exists.
func (c *Component) TaskSpace(ctx context.Context, id string) (string, bool) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return "", false
	}
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(id); i >= 0 {
		return sc.Tasks[i].Space, true
	}
	return "", false
}

// ResolveFallbackTarget picks the session and machine for a briefing fallback send.
func (c *Component) ResolveFallbackTarget(ctx context.Context, task modapi.BriefTaskInfo, run modapi.BriefScheduleRun) (sessionID, machineID, machineName string, ok bool) {
	sessionID = cmp.Or(run.SessionID, task.SessionID, task.RunSessionID, c.host.SettingsMain(ctx))
	machine := cmp.Or(run.MachineID, task.MachineID, c.host.SettingsMachineID(ctx))
	m, found := c.host.Device(ctx, machine)
	if !found {
		return "", "", "", false
	}
	return sessionID, m.ID, m.Name, true
}
