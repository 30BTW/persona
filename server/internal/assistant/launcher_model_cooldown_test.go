//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"strings"
	"testing"
	"time"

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
			s.recordHealth(t.Context(), "l4", "agy", healthResult{agent: "agy", model: "gemini-4-carbon", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset, source: healthSourceSession})
			f.checks["l4/agy"] = proto.LauncherCheck{OK: true, Agent: "agy", Model: "gemini-4-carbon"}
			s.healthRound(t.Context(), true)
			if n := checkedCount(f, "l4/agy"); n != 0 {
				t.Fatalf("probe during cooldown: %d", n)
			}
			h := healthState(s, "l4", "agy")
			if _, blocked := h.agyModelQuota("gemini-4-carbon"); !blocked {
				t.Fatal("estimate alone cleared quota")
			}
			editHealth(s, "l4", "agy", func(h *LauncherHealth) {
				c := h.ModelCooldowns["model:gemini-4-carbon"]
				c.CheckedAt = time.Now().Add(-agyQuotaCooldownInitial - time.Second)
				h.ModelCooldowns["model:gemini-4-carbon"] = c
			})
			s.healthRound(t.Context(), true)
			if n := checkedCount(f, "l4/agy"); n != 1 {
				t.Fatalf("due cooldown probe count: %d", n)
			}
			if h = healthState(s, "l4", "agy"); h.State != healthOK || len(h.ModelCooldowns) != 0 {
				t.Fatalf("successful call before estimated reset did not recover: %+v", h)
			}
		})
	}
}

func TestAGYQuotaCooldownBackoffIsBoundedAndModelSpecific(t *testing.T) {
	s, _ := launcherHealthHub(t)
	ctx := t.Context()
	reset := time.Now().Add(48 * time.Hour)
	fail := healthResult{agent: "agy", model: "gemini-4-carbon", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset, source: healthSourceCheck}
	for _, want := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		h := s.recordHealth(ctx, "l4", "agy", fail)
		c := h.ModelCooldowns["model:gemini-4-carbon"]
		if c.delay() != want {
			t.Fatalf("cooldown %s, want %s", c.delay(), want)
		}
		if _, due := h.agyQuotaProbe(c.CheckedAt.Add(want - time.Nanosecond)); due {
			t.Fatal("cooldown ended early")
		}
		if model, due := h.agyQuotaProbe(c.CheckedAt.Add(want)); !due || model != "gemini-4-carbon" {
			t.Fatal("cooldown did not become due")
		}
	}
	before := healthState(s, "l4", "agy").ModelCooldowns["model:gemini-4-carbon"]
	s.recordHealth(ctx, "l4", "agy", healthResult{ok: true, agent: "agy", model: "gemini-4-neon-high", source: healthSourceSession})
	after := healthState(s, "l4", "agy").ModelCooldowns["model:gemini-4-carbon"]
	if after != before {
		t.Fatal("healthy model postponed another model's cooldown")
	}
	s.recordHealth(ctx, "l4", "agy", healthResult{ok: true, agent: "agy", model: "gemini-4-carbon", source: healthSourceSession})
	h := healthState(s, "l4", "agy")
	if _, blocked := h.agyModelQuota("gemini-4-carbon"); blocked || h.State != healthOK {
		t.Fatal("successful call during cooldown did not recover")
	}
}

func TestAGYQuotaCooldownChoosesDueModelWithoutUsingReset(t *testing.T) {
	now := time.Now()
	reset := now.Add(48 * time.Hour)
	h := LauncherHealth{Launcher: "agy", Kind: errKindUsageLimit, State: healthFailing, CheckedAt: now, ResetsAt: &reset,
		LimitModels: []string{"model:carbon", "model:hydrogen"}, ModelCooldowns: map[string]modelQuotaCooldown{
			"model:carbon": {Failures: 4, CheckedAt: now}, "model:hydrogen": {Failures: 1, CheckedAt: now.Add(-16 * time.Minute)}}}
	if model, due := h.agyQuotaProbe(now); !due || model != "hydrogen" {
		t.Fatalf("probe=%q due=%v", model, due)
	}
}

func TestAGYSessionQuotaPastEstimateIsNotDiscarded(t *testing.T) {
	s, _ := launcherHealthHub(t)
	reset := time.Now().Add(-time.Hour)
	sess := proto.Session{Launcher: "agy", Agent: "agy", Model: "carbon", UpdatedAt: time.Now().Add(-time.Hour), TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "usage limit reached", TurnErrorResetsAt: &reset}
	s.recordLauncherSessionLimit(t.Context(), "l4", sess)
	h := healthState(s, "l4", "agy")
	if _, blocked := h.agyModelQuota("carbon"); !blocked {
		t.Fatal("past estimate discarded actual failure")
	}
	if _, due := h.agyQuotaProbe(time.Now()); !due {
		t.Fatal("old failure received a fresh cooldown on discovery")
	}
}

func TestAGYQuotaCooldownWakesAtBoundaryInsteadOfNextGeneralTick(t *testing.T) {
	s, _ := launcherHealthHub(t)
	now := time.Now()
	reset := now.Add(48 * time.Hour)
	s.recordHealth(t.Context(), "l4", "agy", healthResult{agent: "agy", model: "carbon", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset})
	editHealth(s, "l4", "agy", func(h *LauncherHealth) {
		c := h.ModelCooldowns["model:carbon"]
		c.CheckedAt = now.Add(-agyQuotaCooldownInitial + 20*time.Second)
		h.ModelCooldowns["model:carbon"] = c
	})
	if wait := s.healthRoundDelay(now, defaultHealthInterval); wait != 20*time.Second {
		t.Fatalf("wake delay %s, want cooldown boundary in 20s", wait)
	}
}

func TestAGYPartialQuotaRecoveryNotifiesModelCatalog(t *testing.T) {
	s, f := launcherHealthHub(t)
	fail := healthResult{agent: "agy", model: "carbon", kind: errKindUsageLimit, err: "usage limit reached", source: healthSourceSession}
	s.recordHealth(t.Context(), "l4", "agy", fail)
	fail.model = "hydrogen"
	s.recordHealth(t.Context(), "l4", "agy", fail)
	before := strings.Count(f.eventTypes(), "launcher_health")
	s.recordHealth(t.Context(), "l4", "agy", healthResult{ok: true, agent: "agy", model: "carbon", source: healthSourceCheck})
	if got := strings.Count(f.eventTypes(), "launcher_health"); got != before+1 {
		t.Fatalf("partial recovery events %d, want %d", got, before+1)
	}
}
