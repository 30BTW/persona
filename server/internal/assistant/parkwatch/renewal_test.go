package parkwatch_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestWatchCanRenewWithStallDetectionDisabled(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := at.Add(8 * time.Hour)
	var disabledGuard, disabledDefault watchstall.Settings
	disabledGuard.SetGuard(false)
	disabledDefault.SetInt("watch_stall_after_minutes", 0)
	for _, tc := range []struct {
		name  string
		cfg   watchstall.Settings
		bound int
	}{
		{"guard off", disabledGuard, 3600},
		{"default bound off", disabledDefault, 0},
		{"per-watch bound off", watchstall.Settings{}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, trigger := range []string{"match", "match_any", "match_regex", "exit_code", "changed"} {
				t.Run(trigger, func(t *testing.T) {
					watch := db.ParkWatchCondition{Risk: "low", Machine: "box", Command: "gh run list", Trigger: trigger, ExitCode: 1, StallAfterS: tc.bound}
					same := proto.RoutineCheckResult{OutputHash: strings.Repeat("a", 64)}
					first := routinecheck.ObserveWatch(watch, db.ParkWatchObservation{}, same, nil, at.Add(time.Minute))
					if parkwatch.WatchCanRenew(tc.cfg, &watch, &watch, &first, false, at, until, first.CheckedAt) {
						t.Fatal("a new round's first reading reset the budget")
					}
					steady := routinecheck.ObserveWatch(watch, first, same, nil, at.Add(6*time.Hour))
					if parkwatch.WatchCanRenew(tc.cfg, &watch, &watch, &steady, false, at, until, until) {
						t.Fatal("unchanged readings reset the budget")
					}
					advanced := proto.RoutineCheckResult{OutputHash: strings.Repeat("b", 64)}
					progress := routinecheck.ObserveWatch(watch, steady, advanced, nil, at.Add(7*time.Hour))
					if !parkwatch.WatchCanRenew(tc.cfg, &watch, &watch, &progress, false, at, until, until) {
						t.Fatal("a changed reading did not earn a fresh round")
					}
				})
			}
		})
	}
}

func TestWatchCanRenewRejectsRepeatedFirstReadingsWhenGuardIsOff(t *testing.T) {
	var cfg watchstall.Settings
	cfg.SetGuard(false)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	watch := db.ParkWatchCondition{Risk: "low", Machine: "box", Command: "gh run list", Trigger: "match"}
	result := proto.RoutineCheckResult{OutputHash: strings.Repeat("a", 64)}
	rapid.Check(t, func(t *rapid.T) {
		at := start
		for range 5 {
			polls := rapid.IntRange(1, 16).Draw(t, "polls in round")
			interval := time.Duration(rapid.IntRange(1, 120).Draw(t, "minutes between polls")) * time.Minute
			var obs db.ParkWatchObservation
			for i := 1; i <= polls; i++ {
				obs = routinecheck.ObserveWatch(watch, obs, result, nil, at.Add(time.Duration(i)*interval))
			}
			until := obs.CheckedAt.Add(time.Minute)
			if parkwatch.WatchCanRenew(cfg, &watch, &watch, &obs, false, at, until, until) {
				t.Fatalf("the same output renewed after %d polls", polls)
			}
			at = until
		}
	})
}
