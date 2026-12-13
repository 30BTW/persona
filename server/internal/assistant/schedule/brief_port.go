package schedule

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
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

func (c *Component) prepareRoutineFacts(ctx context.Context, task *Task, at time.Time, skip func() bool) bool {
	return c.briefing != nil && task.isBriefing() && c.briefing.Prepare(ctx, task, at, skip)
}

func (task Task) isBriefing() bool {
	return (task.Facts || task.Report) && task.PageID == ""
}

func (task Task) briefingSlot(now time.Time, loc *time.Location) time.Time {
	if !task.Enabled || !task.Until.IsZero() && !now.Before(task.Until) {
		return time.Time{}
	}
	due := task.Next(now.Add(-dailyCatchUp), loc)
	if due.IsZero() || due.After(now) {
		return time.Time{}
	}
	if task.Repeat == RepeatCron {
		for next := task.Next(due, loc); !next.IsZero() && !next.After(now); next = task.Next(due, loc) {
			due = next
		}
	}
	if (task.Repeat == RepeatDaily || task.Repeat == RepeatCron) && (!due.After(task.ArmedAt) || now.Sub(due) >= dailyCatchUp) {
		return time.Time{}
	}
	if task.skipMatches(loc) && due.Equal(task.SkipNextAt) {
		return time.Time{}
	}
	return due.UTC()
}

func (sc *Schedule) manualBriefing(task Task, now time.Time, loc *time.Location) (time.Time, proto.Session, error) {
	slot := task.briefingSlot(now, loc)
	for _, run := range slices.Backward(sc.Runs) {
		if run.RefID != task.ID || run.Due.IsZero() || run.Due.Before(task.ArmedAt) {
			continue
		}
		if slot.IsZero() && (!run.Manual || !run.Due.Equal(run.Of)) && !now.Before(run.Due) && now.Sub(run.Due) < dailyCatchUp {
			slot = run.Due.UTC()
		}
		if !run.Due.Equal(slot) && !run.Due.Equal(now) {
			continue
		}
		if run.Status == RunSkipped {
			return time.Time{}, proto.Session{}, nil
		}
		if run.Status == RunOK && run.SessionID != "" {
			return slot, proto.Session{MachineID: run.MachineID, SessionID: run.SessionID}, nil
		}
		return slot, proto.Session{}, ErrTaskBusy
	}
	pending := slot.IsZero() && task.StatusRun.Before(task.LastRun) && !now.Before(task.LastRun) && now.Sub(task.LastRun) < dailyCatchUp
	if pending || (!slot.IsZero() && !task.LastRun.Before(slot)) || task.LastRun.Equal(now) {
		return slot, proto.Session{}, ErrTaskBusy
	}
	if slot.IsZero() && task.Enabled && (task.Until.IsZero() || now.Before(task.Until)) {
		slot = now.UTC()
	}
	return slot, proto.Session{}, nil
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
	store := c.store()
	if _, ok := sc.BriefFallbacks[key]; ok || sc.writerEpoch != writerEpoch(store) {
		return false
	}
	if store == nil && strings.HasPrefix(key, "sent:") {
		return true
	}
	now := time.Now().UTC()
	next := maps.Clone(sc.BriefFallbacks)
	if next == nil {
		next = map[string]time.Time{}
	}
	next[key] = now
	if store != nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if cas, ok := store.(settingRevisionCAS); ok {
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
				sc.BriefFallbacks, sc.FallbacksRev = fresh, freshRev
				if _, exists := fresh[key]; exists {
					return false
				}
				cur = maps.Clone(fresh)
				cur[key] = now
			}
			c.host.Logf("briefing fallback receipt %s: %v", key, ErrScheduleCASConflict)
			return false
		}
		if err := store.PutSetting(wctx, BriefFallbacksKey, next); err != nil {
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
	sc, err := c.LockedSchedule(c.host.RunCtx())
	if err != nil {
		return
	}
	index := slices.IndexFunc(sc.Runs, func(run ScheduleRun) bool { return run.ID == failed.ID && run.RefID == taskID })
	if index < 0 {
		sc.Mu.Unlock()
		return
	}
	run := sc.Runs[index]
	sc.Mu.Unlock()
	if !run.Manual && !run.Retried && !run.DeliveryUnknown && run.Status == RunFailed {
		c.scheduleNotStartedRetry(run)
	}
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
