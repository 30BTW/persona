package livesnapshot

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// A slow digest does not hold the snapshot up while the last one is usable, and runs on for the next read.
func TestDigestWaitsOnlyWithoutAUsableOne(t *testing.T) {
	const stale = 30 * time.Minute
	for name, tc := range map[string]struct {
		age, takes time.Duration // age 0: no reading yet
		want       string
	}{
		"quick":           {time.Minute, digestWait / 2, "new"},
		"slow":            {time.Minute, 2 * time.Second, "last"},
		"slow, too old":   {stale + time.Minute, 2 * time.Second, "new"},
		"slow, none read": {0, 2 * time.Second, "new"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // the waits pass on the bubble's clock
				var last Reading
				if tc.age > 0 {
					last.snap = &prompts.Snapshot{Now: time.Now().Add(-tc.age), KB: "last"}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				finished := false
				got := Digest(ctx, last, stale, func(ctx context.Context) string {
					time.Sleep(tc.takes) // sleep-ok: the read's own time, on the bubble's clock
					finished = ctx.Err() == nil
					return "new"
				})
				cancel()
				if got != tc.want {
					t.Fatalf("got the %s digest, want the %s one", got, tc.want)
				}
				time.Sleep(tc.takes) // sleep-ok: as above
				synctest.Wait()
				if !finished {
					t.Fatal("the read was cut off")
				}
			})
		})
	}
}
