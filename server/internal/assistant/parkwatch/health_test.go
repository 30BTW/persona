package parkwatch

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestWatchCanRenew(t *testing.T) {
	until := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	at, now := until.Add(-8*time.Hour), until.Add(time.Hour)
	watch := db.ParkWatchCondition{Risk: "low", Machine: "box", Command: "gh run list", StallAfterS: 3600}
	checked := until.Add(-time.Minute)
	for _, tc := range []struct {
		name   string
		change func(next *db.ParkWatchCondition, obs *db.ParkWatchObservation)
		want   bool
	}{
		{"advancing past max wait", func(next *db.ParkWatchCondition, obs *db.ParkWatchObservation) {}, true},
		{"steady below stall bound at deadline", func(_ *db.ParkWatchCondition, obs *db.ParkWatchObservation) {
			obs.LastChangeAt = until.Add(-30 * time.Minute)
		}, true},
		{"stalled before deadline", func(_ *db.ParkWatchCondition, obs *db.ParkWatchObservation) {
			obs.LastChangeAt = until.Add(-2 * time.Hour)
		}, false},
		{"failed", func(_ *db.ParkWatchCondition, obs *db.ParkWatchObservation) {
			obs.Failure = &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed}
		}, false},
		{"no successful check", func(_ *db.ParkWatchCondition, obs *db.ParkWatchObservation) {
			obs.CheckedAt = time.Time{}
		}, false},
		{"different command", func(next *db.ParkWatchCondition, _ *db.ParkWatchObservation) { next.Command = "gh run view 42" }, false},
		{"approval required", func(next *db.ParkWatchCondition, _ *db.ParkWatchObservation) { next.Risk = "high" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := watch
			obs := db.ParkWatchObservation{CheckedAt: checked, LastChangeAt: checked}
			tc.change(&next, &obs)
			if got := WatchCanRenew(watchstall.Settings{}, &watch, &next, &obs, false, at, until, now); got != tc.want {
				t.Fatalf("renewal = %v, want %v", got, tc.want)
			}
		})
	}
	if WatchCanRenew(watchstall.Settings{}, &watch, &watch, &db.ParkWatchObservation{CheckedAt: checked}, true, at, until, now) {
		t.Fatal("a stopped watch must keep the ordinary limit")
	}
}
