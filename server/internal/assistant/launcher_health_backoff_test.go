//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherHealthTransientRecoveryWithGeneralScansOff(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.launcherList = append(f.launcherList, dshRuntimeLauncher)
	ctx := t.Context()
	s.models().RecordHealth(ctx, "l4", "dsh", models.HealthResult{Err: "TLS EOF", Source: models.HealthSourceStart})
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "401 invalid API key", Source: models.HealthSourceStart})

	s.models().HealthRound(ctx, true)
	if got := checkedNow(f); len(got) != 0 {
		t.Fatalf("checked a fresh failure: %v", got)
	}
	editHealth(s, "l4", "dsh", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-5 * time.Minute) })
	s.models().HealthRound(ctx, true)
	s.models().HealthRound(ctx, true)
	if got := checkedNow(f); !slices.Equal(got, []string{"l4/dsh"}) {
		t.Fatalf("expected only one recovery probe of the non-default runtime, got %v", got)
	}
	if r := healthState(s, "l4", "dsh"); r.State != models.HealthOK || r.Fails != 0 || r.Kind != "" {
		t.Fatalf("passing probe did not clear the transient failure: %+v", r)
	}
}

func TestLauncherHealthTransientBackoffOnReconnect(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want int
	}{
		{"recently checked", models.HealthOnlineRecheck - time.Minute, 0},
		{"due on reconnect", models.HealthOnlineRecheck + 2*time.Minute, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				d := Device{ID: "l4", Reachable: true}
				s.models().RecordHealth(ctx, d.ID, "work", models.HealthResult{Err: "TLS EOF", Source: models.HealthSourceCheck})
				editHealth(s, d.ID, "work", func(r *models.LauncherHealth) {
					r.Fails = 3
					r.CheckedAt = time.Now().Add(-tc.age)
				})
				s.models().CheckMachine(ctx, d, s.models().HealthConfig(ctx), true, "")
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
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "TLS EOF", Source: models.HealthSourceCheck})
	for i, delay := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		editHealth(s, "l4", "work", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-delay) })
		s.models().HealthRound(ctx, true)
		if n := checkedCount(f, "l4/work"); n != i+1 {
			t.Fatalf("after retry %d: %d checks", i+1, n)
		}
	}
	if r := healthState(s, "l4", "work"); r.State != models.HealthFailing || r.Kind != models.ErrKindOther || r.Fails != 4 {
		t.Fatalf("expected four consecutive recorded failures, got %+v", r)
	}
	editHealth(s, "l4", "work", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-time.Hour) })
	s.models().HealthRound(ctx, true)
	if n := checkedCount(f, "l4/work"); n != 3 {
		t.Fatalf("exhausted retry ran with general scans off: %d checks", n)
	}
}

func TestLauncherHealthNormalIntervalAfterTransientBudgetAndForAuth(t *testing.T) {
	for _, failure := range []models.HealthResult{{Err: "TLS EOF"}, {Err: "401 invalid API key"}} {
		t.Run(failure.Err, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			ctx := t.Context()
			f.checks["l4/work"] = proto.LauncherCheck{Agent: "claude", Error: failure.Err}
			s.models().RecordHealth(ctx, "l4", "work", failure)
			cfg := s.models().HealthConfig(ctx)
			d := Device{ID: "l4", Reachable: true}
			editHealth(s, d.ID, "work", func(r *models.LauncherHealth) {
				if r.Kind == models.ErrKindOther {
					r.Fails = 4
				}
				r.CheckedAt = time.Now().Add(-cfg.Interval + time.Minute)
			})
			s.models().CheckMachine(ctx, d, cfg, false, "")
			if n := checkedCount(f, "l4/work"); n != 0 {
				t.Fatalf("checked %d times before the regular interval elapsed", n)
			}
			editHealth(s, d.ID, "work", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-cfg.Interval) })
			s.models().CheckMachine(ctx, d, cfg, false, "")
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
	before := s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "TLS EOF", At: time.Now().Add(-time.Hour)})
	for i, delay := range []time.Duration{10 * time.Minute, 20 * time.Minute, 0} {
		s.models().HealthRound(ctx, true)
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
		miss := h.TransientMisses["work"]
		if at := h.TransientRetryAt(time.Now(), models.DefaultHealthInterval); !at.Equal(miss.At.Add(delay)) {
			t.Fatalf("next retry from persisted state = %v, want %v", at, miss.At.Add(delay))
		}
		editHealth(s, "l4", "work", func(r *models.LauncherHealth) {
			miss.At = time.Now().Add(-delay)
			r.TransientMisses["work"] = miss
		})
	}
	s.models().HealthRound(ctx, true)
	if attempts != 3 {
		t.Fatalf("exhausted retry ran after restart: %d attempts", attempts)
	}
}

func TestLauncherHealthRoundDelayRecoveryBoundaries(t *testing.T) {
	s, _ := launcherHealthHub(t)
	now := time.Now()
	reset := now.Add(20 * time.Second)
	s.models().RecordHealth(t.Context(), "l4", "work", models.HealthResult{Err: "usage limit reached", ResetsAt: &reset})
	if wait := s.models().HealthRoundDelay(now, models.DefaultHealthInterval); wait != 20*time.Second+limitContinueAfter {
		t.Fatalf("quota wake delay = %v, want reset plus grace period", wait)
	}
	s.models().RecordHealth(t.Context(), "box", "work", models.HealthResult{Err: "TLS EOF", At: now.Add(-5*time.Minute + 10*time.Second)})
	editHealth(s, "box", "work", func(r *models.LauncherHealth) {
		// The channel's aggregate describes a persistent failure on another protocol.
		r.Endpoints = []assistantwire.EndpointHealth{
			{Launcher: "work-codex", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorOther, CheckedAt: r.CheckedAt},
			{Launcher: "work", State: assistantwire.LauncherHealthFailing, Kind: assistantwire.LauncherErrorAuth, CheckedAt: now},
		}
		r.Kind, r.CheckedAt = models.ErrKindAuth, now
	})
	if wait := s.models().HealthRoundDelay(now, models.DefaultHealthInterval); wait != 10*time.Second {
		t.Fatalf("transient endpoint wake delay = %v, want 10s", wait)
	}
	if wait := s.models().HealthRoundDelay(now.Add(10*time.Second-time.Millisecond), models.DefaultHealthInterval); wait != time.Second {
		t.Fatalf("subsecond wake delay = %v, want a 1s floor", wait)
	}
	if wait := s.models().HealthRoundDelay(reset.Add(limitContinueAfter), models.DefaultHealthInterval); wait != models.HealthTick {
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
				go s.models().HealthLoop(ctx)
				synctest.Wait()

				failure := models.HealthResult{Err: "TLS EOF", Source: models.HealthSourceCheck}
				wait := 2 * time.Minute
				if quota {
					reset := time.Now().Add(20 * time.Second)
					failure = models.HealthResult{Err: "usage limit reached", ResetsAt: &reset, Source: models.HealthSourceSession}
					wait = 20*time.Second + limitContinueAfter
				}
				s.models().RecordHealth(ctx, "l4", "work", failure)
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
				if r := healthState(s, "l4", "work"); r.State != models.HealthOK || r.ResetsAt != nil {
					t.Fatalf("passing probe left a failure record: %+v", r)
				}
			})
		})
	}
}
