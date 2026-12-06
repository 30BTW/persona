//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAGYQuotaCooldownAndManualResetRecovery(t *testing.T) {
	for _, futureReset := range []bool{false, true} {
		name := "past-estimate"
		if futureReset {
			name = "future-estimate"
		}
		t.Run(name, func(t *testing.T) {
			s, f := launcherHealthHub(t)
			f.hello.Agents.LauncherHealth.Enabled = nil
			f.launcherList = append(f.launcherList, agyRuntimeLauncher)
			reset := time.Now().Add(-time.Hour)
			if futureReset {
				reset = time.Now().Add(48 * time.Hour)
			}
			s.models().RecordHealth(t.Context(), "l4", "agy", models.HealthResult{Agent: "agy", Model: "gemini-4-carbon", Kind: models.ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset, Source: models.HealthSourceSession})
			f.checks["l4/agy"] = proto.LauncherCheck{OK: true, Agent: "agy", Model: "gemini-4-carbon"}
			s.models().HealthRound(t.Context(), true)
			if n := checkedCount(f, "l4/agy"); n != 0 {
				t.Fatalf("probe during cooldown: %d", n)
			}
			h := healthState(s, "l4", "agy")
			if _, blocked := h.AgyModelQuota("gemini-4-carbon"); !blocked {
				t.Fatal("estimate alone cleared quota")
			}
			editHealth(s, "l4", "agy", func(h *models.LauncherHealth) {
				c := h.ModelCooldowns["model:gemini-4-carbon"]
				c.CheckedAt = time.Now().Add(-models.AgyQuotaCooldownInitial - time.Second)
				h.ModelCooldowns["model:gemini-4-carbon"] = c
			})
			s.models().HealthRound(t.Context(), true)
			if n := checkedCount(f, "l4/agy"); n != 1 {
				t.Fatalf("due cooldown probe count: %d", n)
			}
			if h = healthState(s, "l4", "agy"); h.State != models.HealthOK || len(h.ModelCooldowns) != 0 {
				t.Fatalf("successful call before estimated reset did not recover: %+v", h)
			}
		})
	}
}

func TestAGYQuotaCooldownBackoffIsBoundedAndModelSpecific(t *testing.T) {
	s, _ := launcherHealthHub(t)
	ctx := t.Context()
	reset := time.Now().Add(48 * time.Hour)
	fail := models.HealthResult{Agent: "agy", Model: "gemini-4-carbon", Kind: models.ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset, Source: models.HealthSourceCheck}
	for _, want := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		h := s.models().RecordHealth(ctx, "l4", "agy", fail)
		c := h.ModelCooldowns["model:gemini-4-carbon"]
		if c.Delay() != want {
			t.Fatalf("cooldown %s, want %s", c.Delay(), want)
		}
		if _, due := h.AgyQuotaProbe(c.CheckedAt.Add(want - time.Nanosecond)); due {
			t.Fatal("cooldown ended early")
		}
		if model, due := h.AgyQuotaProbe(c.CheckedAt.Add(want)); !due || model != "gemini-4-carbon" {
			t.Fatal("cooldown did not become due")
		}
	}
	before := healthState(s, "l4", "agy").ModelCooldowns["model:gemini-4-carbon"]
	s.models().RecordHealth(ctx, "l4", "agy", models.HealthResult{Ok: true, Agent: "agy", Model: "gemini-4-neon-high", Source: models.HealthSourceSession})
	after := healthState(s, "l4", "agy").ModelCooldowns["model:gemini-4-carbon"]
	if after != before {
		t.Fatal("healthy model postponed another model's cooldown")
	}
	s.models().RecordHealth(ctx, "l4", "agy", models.HealthResult{Ok: true, Agent: "agy", Model: "gemini-4-carbon", Source: models.HealthSourceSession})
	h := healthState(s, "l4", "agy")
	if _, blocked := h.AgyModelQuota("gemini-4-carbon"); blocked || h.State != models.HealthOK {
		t.Fatal("successful call during cooldown did not recover")
	}
}

func TestAGYSessionQuotaPastEstimateIsNotDiscarded(t *testing.T) {
	s, _ := launcherHealthHub(t)
	reset := time.Now().Add(-time.Hour)
	sess := proto.Session{Launcher: "agy", Agent: "agy", Model: "carbon", UpdatedAt: time.Now().Add(-time.Hour), TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "usage limit reached", TurnErrorResetsAt: &reset}
	s.models().RecordLauncherSessionLimit(t.Context(), "l4", sess)
	h := healthState(s, "l4", "agy")
	if _, blocked := h.AgyModelQuota("carbon"); !blocked {
		t.Fatal("past estimate discarded actual failure")
	}
	if _, due := h.AgyQuotaProbe(time.Now()); !due {
		t.Fatal("old failure received a fresh cooldown on discovery")
	}
}

func TestAGYQuotaCooldownWakesAtBoundaryInsteadOfNextGeneralTick(t *testing.T) {
	s, _ := launcherHealthHub(t)
	now := time.Now()
	reset := now.Add(48 * time.Hour)
	s.models().RecordHealth(t.Context(), "l4", "agy", models.HealthResult{Agent: "agy", Model: "carbon", Kind: models.ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset})
	editHealth(s, "l4", "agy", func(h *models.LauncherHealth) {
		c := h.ModelCooldowns["model:carbon"]
		c.CheckedAt = now.Add(-models.AgyQuotaCooldownInitial + 20*time.Second)
		h.ModelCooldowns["model:carbon"] = c
	})
	if wait := s.models().HealthRoundDelay(now, models.DefaultHealthInterval); wait != 20*time.Second {
		t.Fatalf("wake delay %s, want cooldown boundary in 20s", wait)
	}
}

func TestAGYPartialQuotaRecoveryNotifiesModelCatalog(t *testing.T) {
	s, f := launcherHealthHub(t)
	fail := models.HealthResult{Agent: "agy", Model: "carbon", Kind: models.ErrKindUsageLimit, Err: "usage limit reached", Source: models.HealthSourceSession}
	s.models().RecordHealth(t.Context(), "l4", "agy", fail)
	fail.Model = "hydrogen"
	s.models().RecordHealth(t.Context(), "l4", "agy", fail)
	before := strings.Count(f.eventTypes(), "launcher_health")
	s.models().RecordHealth(t.Context(), "l4", "agy", models.HealthResult{Ok: true, Agent: "agy", Model: "carbon", Source: models.HealthSourceCheck})
	if got := strings.Count(f.eventTypes(), "launcher_health"); got != before+1 {
		t.Fatalf("partial recovery events %d, want %d", got, before+1)
	}
}
