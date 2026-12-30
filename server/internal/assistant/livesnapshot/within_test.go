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
				var c Cache
				if tc.age > 0 {
					c.last.snap = &prompts.Snapshot{Now: time.Now().Add(-tc.age), KB: "last"}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				finished := false
				got := c.Digest(ctx, stale, func(ctx context.Context) string {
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

// While a slow digest is still being read, the next snapshot does not start a second read; the one after it does.
func TestDigestReadsOnceAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the waits pass on the bubble's clock
		c, reads := Cache{last: Reading{snap: &prompts.Snapshot{Now: time.Now(), KB: "last"}}}, 0
		digest := func() string {
			return c.Digest(t.Context(), time.Hour, func(context.Context) string {
				reads++
				time.Sleep(time.Minute) // sleep-ok: the read's own time, on the bubble's clock
				return "new"
			})
		}
		a, b := digest(), digest()
		synctest.Wait()
		if a != "last" || b != "last" || reads != 1 {
			t.Fatalf("got %q and %q from %d reads, want the last digest twice from one read", a, b, reads)
		}
		time.Sleep(time.Minute) // sleep-ok: as above
		synctest.Wait()
		digest()
		synctest.Wait()
		if reads != 2 {
			t.Fatalf("%d reads after the first one ended, want 2", reads)
		}
		time.Sleep(time.Minute) // sleep-ok: as above
	})
}
