package autopull

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestBuildDirectionRowAndPredictOutcome(t *testing.T) {
	now := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)

	// Expired backoff: QualityBackoffActive must be false while keeping Streak=2 and Reason.
	rowExpired := BuildDirectionRow(
		NewDirectionStatusInput("lead1", "Alpha", now).
			WithInventory(0, 1, 0, 0, 0, false).
			WithRepoAndQuality(1, QualityState{
				effectiveCooldown: 48 * time.Hour,
				backoffActive:     false,
				consecutiveBad:    2,
				reason:            "2 consecutive rejections",
			}).
			WithMode(true, true, true, true).
			WithHealth(true, false, true, true, true, "", false, nil),
	)
	if rowExpired.QualityBackoffActive || rowExpired.QualityBackoffStreak != 2 || rowExpired.ReplenishCooldownHours != 48 {
		t.Fatalf("expired backoff row mismatch: %+v", rowExpired)
	}
	if rowExpired.LastOutcome != assistantwire.SelfCheckAutopullNotYetSwept {
		t.Fatalf("expected not_yet_swept when expired backoff allows replenish, got %q", rowExpired.LastOutcome)
	}

	// Zero reachable devices predicts leader_offline before quota_limit/no_headroom.
	if got := PredictOutcome(DirectionStatusInput{
		anyReachable: false, quotaBlocked: true, anyHeadroom: false,
	}); got != assistantwire.SelfCheckAutopullLeaderOffline {
		t.Fatalf("0 reachable predicted %q, want leader_offline", got)
	}

	// Un-swept replenish invokes replenishCapOutcomeFn to report no_headroom/quota_limit.
	if got := PredictOutcome(DirectionStatusInput{
		effectiveCap: 1, boundRepoCount: 1, replenishActive: true, replenishStateLoaded: true,
		anyReachable: true, anyHeadroom: true, dirMachineOnline: true, dirSessionReadOK: true,
		replenishCapOutcomeFn: func() assistantwire.SelfCheckAutopullOutcome {
			return assistantwire.SelfCheckAutopullNoHeadroom
		},
	}); got != assistantwire.SelfCheckAutopullNoHeadroom {
		t.Fatalf("un-swept replenish cap predicted %q, want no_headroom", got)
	}

	// Unloaded replenish state must not falsely predict replenish not_yet_swept.
	if got := PredictOutcome(DirectionStatusInput{
		effectiveCap: 1, boundRepoCount: 1, replenishActive: true, replenishStateLoaded: false,
		anyReachable: true, anyHeadroom: true, dirMachineOnline: true, dirSessionReadOK: true,
	}); got != assistantwire.SelfCheckAutopullNoReadyTodos {
		t.Fatalf("unloaded replenish predicted %q, want no_ready_todos", got)
	}

	// Disabled mode always overrides outcome to disabled.
	rowOff := BuildDirectionRow(DirectionStatusInput{
		directionID: "lead1", activeMode: false, hasRecordedSweep: true,
		recordedSweep: dirSweep{outcome: assistantwire.SelfCheckAutopullWoken, at: now},
	})
	if rowOff.LastOutcome != assistantwire.SelfCheckAutopullDisabled {
		t.Fatalf("disabled mode outcome = %q, want disabled", rowOff.LastOutcome)
	}

	// outcomes mode: activeMode=true with replenishActive=false predicts ready-todo sweeps
	// normally, while falling through to no_ready_todos / all_rest_or_external instead of replenish.
	outcomesReady := BuildDirectionRow(
		NewDirectionStatusInput("lead1", "Alpha", now).
			WithInventory(0, 1, 1, 1, 0, false).
			WithRepoAndQuality(1, QualityState{effectiveCooldown: 24 * time.Hour}).
			WithMode(true, true, false, true).
			WithHealth(true, false, true, true, true, "", false, nil),
	)
	if outcomesReady.LastOutcome != assistantwire.SelfCheckAutopullNotYetSwept {
		t.Fatalf("outcomes ready outcome = %q, want not_yet_swept", outcomesReady.LastOutcome)
	}
	outcomesEmpty := BuildDirectionRow(
		NewDirectionStatusInput("lead1", "Alpha", now).
			WithInventory(0, 1, 0, 0, 0, false).
			WithRepoAndQuality(1, QualityState{effectiveCooldown: 24 * time.Hour}).
			WithMode(true, true, false, true).
			WithHealth(true, false, true, true, true, "", false, nil),
	)
	if outcomesEmpty.LastOutcome != assistantwire.SelfCheckAutopullNoReadyTodos {
		t.Fatalf("outcomes empty repo-bound outcome = %q, want no_ready_todos", outcomesEmpty.LastOutcome)
	}
}
