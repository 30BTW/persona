package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

type switchPressure struct{ high atomic.Bool }

func (s *switchPressure) Read(context.Context) pressure.Reading {
	if s.high.Load() {
		return pressure.Reading{Tier: pressure.L2, Reasons: []string{"mem_soft_limit"}}
	}
	return pressure.Reading{}
}

// A pass suspended on host pressure is not a failed try: the tick holds it for its cool-off and while the host stays at
// L2, then runs it again.
func TestTickRunsASuspendedDailyAgainOnceThePressureFalls(t *testing.T) {
	a, _ := toolApp(t)
	a.c.Live = &curate.Live{}
	var mu sync.Mutex
	now := time.Date(2026, 12, 7, 13, 30, 0, 0, time.UTC)
	a.c.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
	a.c.Cfg.DailyAt, a.c.Cfg.WeeklyAt, a.c.Cfg.FastMinutes, a.c.Cfg.BackfillDays, a.c.Cfg.RerunRange = "03:30", "", 0, 0, ""
	a.hubLoc = time.UTC
	src := &switchPressure{}
	src.high.Store(true)
	a.c.Pressure = src
	a.c.TuneGovernor = func(g *pressure.Governor) {
		var clock sync.Mutex
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		g.Now = func() time.Time {
			clock.Lock()
			defer clock.Unlock()
			return at
		}
		g.Sleep = func(ctx context.Context, d time.Duration) error {
			clock.Lock()
			at = at.Add(d)
			clock.Unlock()
			return ctx.Err()
		}
	}
	const day = "2026-12-06"

	a.tick(t.Context())
	waitUntilIdle(t, a, 10*time.Second)
	if a.attempted(day) || a.ran("daily", day) {
		t.Fatal("daily pass started before the host-pressure gate")
	}
	a.mu.Lock()
	a.suspended = map[string]suspendedPass{
		day: {wait: suspendCoolOff, next: now.Add(suspendCoolOff), owed: true},
	}
	a.mu.Unlock()

	var starts []string
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		starts = append(starts, kind+" "+period)
		return true
	}
	src.high.Store(false)
	a.tick(t.Context()) // within the cool-off
	src.high.Store(true)
	advance(suspendCoolOff)
	a.tick(t.Context()) // the cool-off is over, the pressure is not
	if len(starts) != 0 {
		t.Fatalf("started while held: %v", starts)
	}
	src.high.Store(false)
	a.startPassForTest = nil
	a.tick(t.Context())
	waitUntilIdle(t, a, 10*time.Second)
	a.mu.Lock()
	_, still := a.suspended[day]
	lastErr := a.lastErr
	a.mu.Unlock()
	if still || lastErr != "" || !a.ran("daily", day) {
		t.Fatalf("after the pressure fell: held=%v lastErr=%q ran=%v", still, lastErr, a.ran("daily", day))
	}
}

func TestPressureHighSkipsSynthButAppliesRerunRequest(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	src := &switchPressure{}
	src.high.Store(true)
	a.c.Pressure = src
	const day = "2026-12-04"
	seedValidCompletedDailyRun(a, day, time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC))
	a.c.St.Lock()
	a.c.St.S.Reruns = append(a.c.St.S.Reruns, day+"@"+schema.DailyPrompt)
	a.c.St.S.RerunQueue = []string{day}
	a.c.St.Unlock()
	if _, err := a.queueRerun(day, day, now.Format("2006-01-02"), false); err != nil {
		t.Fatalf("queue rerun: %v", err)
	}
	var starts []string
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		starts = append(starts, kind+" "+period)
		return true
	}
	a.tick(t.Context())
	if len(starts) != 0 {
		t.Fatalf("model curation started under pressure: %v", starts)
	}
	a.rerunsMu.Lock()
	pending := a.readReruns()
	a.rerunsMu.Unlock()
	if len(pending) != 0 {
		t.Fatalf("applyReruns did not consume the request: %+v", pending)
	}
	a.c.St.Lock()
	queued := append([]string(nil), a.c.St.S.RerunQueue...)
	a.c.St.Unlock()
	if len(queued) != 1 || queued[0] != day {
		t.Fatalf("applied rerun queue = %v, want [%s]", queued, day)
	}
}

func TestPressureHighDefersMonthlyOverviewBeforeWeeklyReport(t *testing.T) {
	a, pid, _ := overviewApp(t)
	h := &notifyHub{}
	a.hubAPI = h
	a.hubLoc = time.UTC
	a.c.OnPublish = nil
	a.c.Cfg.DailyAt, a.c.Cfg.WeeklyAt = "", "03:00"
	a.c.Cfg.FastMinutes, a.c.Cfg.BackfillDays, a.c.Cfg.RerunRange = 0, 0, ""
	a.hubLoc = time.UTC

	now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC) // first Monday; W44 needs the October overview.
	a.c.Now = func() time.Time { return now }
	lastWeek := curate.ISOWeek("2026-11-01")
	actualMonday := time.Now().UTC().AddDate(0, 0, -int((time.Now().UTC().Weekday()+6)%7))
	actualWeek := curate.ISOWeek(actualMonday.AddDate(0, 0, -1).Format("2006-01-02"))

	a.c.St.Lock()
	a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun(lastWeek))
	if actualWeek != lastWeek {
		a.c.St.S.Runs = append(a.c.St.S.Runs, weeklyRun(actualWeek))
	}
	a.c.St.Unlock()
	if err := a.ov.Update(func(s *overview.State) (bool, error) {
		s.Weeks[lastWeek] = &overview.Run{Changed: []string{pid}}
		s.Weeks[actualWeek] = &overview.Run{Changed: []string{pid}}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if month := a.monthDue(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), lastWeek); month != "2026-10" {
		t.Fatalf("monthDue = %q, want 2026-10", month)
	}

	src := &switchPressure{}
	src.high.Store(true)
	a.c.Pressure = src
	var starts []string
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		starts = append(starts, kind+" "+period)
		if kind == kindOverviewMonth {
			if err := a.ov.Update(func(s *overview.State) (bool, error) {
				s.Months[period] = &overview.Run{Changed: []string{pid}}
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return true
	}

	a.tick(t.Context())
	if len(starts) != 0 || len(h.sent) != 0 {
		t.Fatalf("pressure high started work or sent report: starts=%v reports=%d", starts, len(h.sent))
	}

	src.high.Store(false)
	a.tick(t.Context())
	if len(starts) != 1 || starts[0] != kindOverviewMonth+" 2026-10" || len(h.sent) != 0 {
		t.Fatalf("pressure release did not run monthly before report: starts=%v reports=%d", starts, len(h.sent))
	}

	a.tick(t.Context())
	if len(starts) != 1 || len(h.sent) == 0 {
		t.Fatalf("weekly report did not follow monthly completion: starts=%v reports=%d", starts, len(h.sent))
	}
}

// Past midnight a suspended scheduled day is no longer yesterday: the tick still runs it. A suspended rerun is left to
// its own queue.
func TestTickRunsAnOwedDayAfterMidnight(t *testing.T) {
	a, _ := toolApp(t)
	now := time.Date(2026, 12, 8, 0, 10, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Cfg.DailyAt, a.c.Cfg.WeeklyAt, a.c.Cfg.FastMinutes, a.c.Cfg.BackfillDays, a.c.Cfg.RerunRange = "03:30", "", 0, 0, ""
	a.hubLoc = time.UTC
	a.c.Pressure = &switchPressure{}
	var starts []string
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		starts = append(starts, kind+" "+period)
		return true
	}
	a.mu.Lock()
	a.suspendLocked("daily", "2026-12-05", now.Add(-time.Hour), false)
	a.suspendLocked("daily", "2026-12-06", now.Add(-time.Hour), true)
	a.suspendLocked("daily", "2026-12-06", now.Add(-time.Hour), false) // suspended again on a later run: still owed
	a.mu.Unlock()
	a.tick(t.Context())
	if len(starts) != 1 || starts[0] != "daily 2026-12-06" {
		t.Fatalf("starts = %v", starts)
	}
}

func TestSuspensionCoolOffDoublesUpToItsBound(t *testing.T) {
	a := newApp()
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tried = []string{"2026-12-06", "backfill@2026-12-01"}
	for _, want := range []time.Duration{1, 2, 4, 8, 15, 15} {
		a.suspendLocked("daily", "2026-12-06", now, false)
		if got := a.suspended["2026-12-06"]; got.wait != want*time.Minute || !got.next.Equal(now.Add(got.wait)) {
			t.Fatalf("cool-off = %+v, want %d min", got, want)
		}
	}
	if len(a.tried) != 1 || a.tried[0] != "backfill@2026-12-01" {
		t.Fatalf("tried = %v", a.tried)
	}
}
