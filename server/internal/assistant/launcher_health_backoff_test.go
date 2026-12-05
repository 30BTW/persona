//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherHealthTransientRetrySchedule(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name     string
		kind     string
		state    string
		fails    int
		interval time.Duration
		wait     time.Duration
	}{
		{"first other failure", errKindOther, healthFailing, 1, time.Hour, 5 * time.Minute},
		{"second timeout", errKindTimeout, healthFailing, 2, time.Hour, 10 * time.Minute},
		{"third failure while blocked", errKindOther, healthBlocked, 3, time.Hour, 20 * time.Minute},
		{"capped by interval", errKindTimeout, healthFailing, 3, 7 * time.Minute, 7 * time.Minute},
		{"retry budget exhausted", errKindOther, healthFailing, 4, time.Hour, 0},
		{"repair in progress", errKindTimeout, healthRepairing, 2, time.Hour, 0},
		{"healthy", "", healthOK, 0, time.Hour, 0},
		{"auth", errKindAuth, healthFailing, 1, time.Hour, 0},
		{"model route", errKindModelRoute, healthFailing, 1, time.Hour, 0},
		{"outdated CLI", errKindCLIOutdated, healthFailing, 1, time.Hour, 0},
		{"onboarding", errKindOnboarding, healthFailing, 1, time.Hour, 0},
		{"terminal", errKindNotInTerminal, healthBlocked, 1, time.Hour, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := LauncherHealth{State: tc.state, Kind: tc.kind, Fails: tc.fails, CheckedAt: now}
			var want time.Time
			if tc.wait > 0 {
				want = now.Add(tc.wait)
			}
			if at := r.transientRetryAt(now, tc.interval); !at.Equal(want) {
				t.Fatalf("next transient retry = %v, want %v", at, want)
			}
		})
	}
	r := LauncherHealth{State: healthFailing, Kind: errKindOther, Fails: 1, CheckedAt: now.Add(-healthStale)}
	if at := r.transientRetryAt(now, time.Hour); !at.IsZero() {
		t.Fatalf("stale fault still scheduled for %v", at)
	}
}

func TestLauncherHealthTransientRecoveryWithGeneralScansOff(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.launcherList = append(f.launcherList, dshRuntimeLauncher)
	ctx := t.Context()
	s.recordHealth(ctx, "l4", "dsh", healthResult{err: "TLS EOF", source: healthSourceStart})
	s.recordHealth(ctx, "l4", "work", healthResult{err: "401 invalid API key", source: healthSourceStart})

	s.healthRound(ctx, true)
	if got := checkedNow(f); len(got) != 0 {
		t.Fatalf("checked a fresh failure: %v", got)
	}
	editHealth(s, "l4", "dsh", func(r *LauncherHealth) { r.CheckedAt = time.Now().Add(-5 * time.Minute) })
	s.healthRound(ctx, true)
	s.healthRound(ctx, true)
	if got := checkedNow(f); !slices.Equal(got, []string{"l4/dsh"}) {
		t.Fatalf("expected only one recovery probe of the non-default runtime, got %v", got)
	}
	if r := healthState(s, "l4", "dsh"); r.State != healthOK || r.Fails != 0 || r.Kind != "" {
		t.Fatalf("passing probe did not clear the transient failure: %+v", r)
	}
}

func TestLauncherHealthTransientBackoffOnReconnect(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want int
	}{
		{"recently checked", healthOnlineRecheck - time.Minute, 0},
		{"due on reconnect", healthOnlineRecheck + 2*time.Minute, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				d := Device{ID: "l4", Reachable: true}
				s.recordHealth(ctx, d.ID, "work", healthResult{err: "TLS EOF", source: healthSourceCheck})
				editHealth(s, d.ID, "work", func(r *LauncherHealth) {
					r.Fails = 3
					r.CheckedAt = time.Now().Add(-tc.age)
				})
				s.checkMachine(ctx, d, s.healthConfig(ctx), true, "")
				if n := checkedCount(f, "l4/work"); n != tc.want {
					t.Fatalf("checks on reconnect = %d, want %d", n, tc.want)
				}
			})
		})
	}
}

func TestLauncherHealthTransientRetryStopsAfterThreeFailures(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.checks["l4/work"] = proto.LauncherCheck{Agent: "claude", Error: "TLS EOF"}
	ctx := t.Context()
	s.recordHealth(ctx, "l4", "work", healthResult{err: "TLS EOF", source: healthSourceCheck})
	for i, delay := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		editHealth(s, "l4", "work", func(r *LauncherHealth) { r.CheckedAt = time.Now().Add(-delay) })
		s.healthRound(ctx, true)
		if n := checkedCount(f, "l4/work"); n != i+1 {
			t.Fatalf("after retry %d: %d checks", i+1, n)
		}
	}
	if r := healthState(s, "l4", "work"); r.State != healthFailing || r.Kind != errKindOther || r.Fails != 4 {
		t.Fatalf("expected four consecutive recorded failures, got %+v", r)
	}
	editHealth(s, "l4", "work", func(r *LauncherHealth) { r.CheckedAt = time.Now().Add(-time.Hour) })
	s.healthRound(ctx, true)
	if n := checkedCount(f, "l4/work"); n != 3 {
		t.Fatalf("exhausted retry ran with general scans off: %d checks", n)
	}
}

func TestLauncherHealthNormalIntervalAfterTransientBudgetAndForAuth(t *testing.T) {
	for _, failure := range []healthResult{{err: "TLS EOF"}, {err: "401 invalid API key"}} {
		t.Run(failure.err, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			ctx := t.Context()
			f.checks["l4/work"] = proto.LauncherCheck{Agent: "claude", Error: failure.err}
			s.recordHealth(ctx, "l4", "work", failure)
			cfg := s.healthConfig(ctx)
			d := Device{ID: "l4", Reachable: true}
			editHealth(s, d.ID, "work", func(r *LauncherHealth) {
				if r.Kind == errKindOther {
					r.Fails = 4
				}
				r.CheckedAt = time.Now().Add(-cfg.interval + time.Minute)
			})
			s.checkMachine(ctx, d, cfg, false, "")
			if n := checkedCount(f, "l4/work"); n != 0 {
				t.Fatalf("checked %d times before the regular interval elapsed", n)
			}
			editHealth(s, d.ID, "work", func(r *LauncherHealth) { r.CheckedAt = time.Now().Add(-cfg.interval) })
			s.checkMachine(ctx, d, cfg, false, "")
			if n := checkedCount(f, "l4/work"); n != 1 {
				t.Fatalf("expected a check at the regular interval, got %d", n)
			}
		})
	}
}

func TestLauncherHealthUnansweredTransientRetriesSpendPersistedBudget(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.hello.Agents.LauncherHealth.Enabled = nil
	ctx := t.Context()
	var attempts int
	f.checkWait = func(context.Context) error {
		attempts++
		return errors.New("node disconnected")
	}
	before := s.recordHealth(ctx, "l4", "work", healthResult{err: "TLS EOF", at: time.Now().Add(-time.Hour)})
	for i, delay := range []time.Duration{10 * time.Minute, 20 * time.Minute, 0} {
		s.healthRound(ctx, true)
		if attempts != i+1 {
			t.Fatalf("got %d attempts, want %d", attempts, i+1)
		}
		s = newServiceOn(t, f, s.store())
		h := healthState(s, "l4", "work")
		if h.Fails != before.Fails || !h.CheckedAt.Equal(before.CheckedAt) || h.Kind != before.Kind {
			t.Fatalf("unanswered probe changed evidence: before %+v, after %+v", before, h)
		}
		if delay == 0 {
			break
		}
		miss := h.transientMisses["work"]
		if at := h.transientRetryAt(time.Now(), defaultHealthInterval); !at.Equal(miss.At.Add(delay)) {
			t.Fatalf("next retry from persisted state = %v, want %v", at, miss.At.Add(delay))
		}
		editHealth(s, "l4", "work", func(r *LauncherHealth) {
			miss.At = time.Now().Add(-delay)
			r.transientMisses["work"] = miss
		})
	}
	s.healthRound(ctx, true)
	if attempts != 3 {
		t.Fatalf("exhausted retry ran after restart: %d attempts", attempts)
	}
}

func TestLauncherHealthRoundDelayRecoveryBoundaries(t *testing.T) {
	s, _ := launcherHealthHub(t)
	now := time.Now()
	reset := now.Add(20 * time.Second)
	s.recordHealth(t.Context(), "l4", "work", healthResult{err: "usage limit reached", resetsAt: &reset})
	if wait := s.healthRoundDelay(now, defaultHealthInterval); wait != 20*time.Second+limitContinueAfter {
		t.Fatalf("quota wake delay = %v, want reset plus grace period", wait)
	}
	s.recordHealth(t.Context(), "box", "work", healthResult{err: "TLS EOF", at: now.Add(-5*time.Minute + 10*time.Second)})
	editHealth(s, "box", "work", func(r *LauncherHealth) {
		// The channel's aggregate describes a persistent failure on another protocol.
		r.Endpoints = []assistantwire.EndpointHealth{
			{Launcher: "work-codex", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorOther, CheckedAt: r.CheckedAt},
			{Launcher: "work", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorAuth, CheckedAt: now},
		}
		r.Kind, r.CheckedAt = errKindAuth, now
	})
	if wait := s.healthRoundDelay(now, defaultHealthInterval); wait != 10*time.Second {
		t.Fatalf("transient endpoint wake delay = %v, want 10s", wait)
	}
	if wait := s.healthRoundDelay(now.Add(10*time.Second-time.Millisecond), defaultHealthInterval); wait != time.Second {
		t.Fatalf("subsecond wake delay = %v, want a 1s floor", wait)
	}
	if wait := s.healthRoundDelay(reset.Add(limitContinueAfter), defaultHealthInterval); wait != healthTick {
		t.Fatalf("overdue records shortened the next tick to %v", wait)
	}
}

func TestLauncherHealthLoopWakesForNewRecoveryDeadline(t *testing.T) {
	for _, quota := range []bool{false, true} {
		name := "transient"
		if quota {
			name = "quota reset"
		}
		t.Run(name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			f.hello.Agents.LauncherHealth.Enabled = nil
			f.hello.Agents.LauncherHealth.IntervalMinutes = 2
			delete(f.checks, "l4/work")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go s.healthLoop(ctx)
				synctest.Wait()

				failure := healthResult{err: "TLS EOF", source: healthSourceCheck}
				wait := 2 * time.Minute
				if quota {
					reset := time.Now().Add(20 * time.Second)
					failure = healthResult{err: "usage limit reached", resetsAt: &reset, source: healthSourceSession}
					wait = 20*time.Second + limitContinueAfter
				}
				s.recordHealth(ctx, "l4", "work", failure)
				<-time.After(wait - time.Nanosecond)
				synctest.Wait()
				if n := checkedCount(f, "l4/work"); n != 0 {
					t.Fatalf("checked %d times before the recovery deadline", n)
				}
				<-time.After(time.Nanosecond)
				synctest.Wait()
				if n := checkedCount(f, "l4/work"); n != 1 {
					t.Fatalf("checked %d times at the recovery deadline, want 1", n)
				}
				if r := healthState(s, "l4", "work"); r.State != healthOK || r.ResetsAt != nil {
					t.Fatalf("passing probe left a failure record: %+v", r)
				}
			})
		})
	}
}
