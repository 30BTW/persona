package models

import (
	"testing"
	"time"
)

func TestAGYQuotaCooldownChoosesDueModelWithoutUsingReset(t *testing.T) {
	now := time.Now()
	reset := now.Add(48 * time.Hour)
	h := LauncherHealth{Launcher: "agy", Kind: ErrKindUsageLimit, State: HealthFailing, CheckedAt: now, ResetsAt: &reset,
		LimitModels: []string{"model:carbon", "model:hydrogen"}, ModelCooldowns: map[string]modelQuotaCooldown{
			"model:carbon": {Failures: 4, CheckedAt: now}, "model:hydrogen": {Failures: 1, CheckedAt: now.Add(-16 * time.Minute)}}}
	if model, due := h.AgyQuotaProbe(now); !due || model != "hydrogen" {
		t.Fatalf("probe=%q due=%v", model, due)
	}
}
