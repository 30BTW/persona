package voice

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// TestNotSentKeptRunNotificationInvariantProperty explores randomized sequences of kept/non-kept
// and resendable/non-resendable notSent calls interleaved with time advances inside synctest and
// verifies that:
//   - every notSent run emits exactly one refusal frame (no silent drops on displacement, no duplicates);
//   - after timers drain, t.late is cleared and no non-resendable run remains in t.refused.
func TestNotSentKeptRunNotificationInvariantProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		type op struct {
			kept       bool
			resendable bool
			sleepMS    int
		}
		n := rapid.IntRange(1, 10).Draw(rt, "n")
		ops := make([]op, n)
		for i := range ops {
			ops[i] = op{
				kept:       rapid.Bool().Draw(rt, fmt.Sprintf("kept_%d", i)),
				resendable: rapid.Bool().Draw(rt, fmt.Sprintf("resend_%d", i)),
				sleepMS:    rapid.IntRange(0, 6000).Draw(rt, fmt.Sprintf("sleep_%d", i)),
			}
		}

		var failMsg string
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			c, tr := newSoftGateTestConv(ctx, cancel)
			go runTrackerOps(ctx, tr)

			wantResendable := map[string]bool{}
			allIDs := make([]string, 0, n)
			for i, o := range ops {
				if o.sleepMS > 0 {
					<-time.After(time.Duration(o.sleepMS) * time.Millisecond)
				}
				r := c.newBoundRun(fmt.Sprintf("task %d", i), fmt.Sprintf("del-%d", i), 0)
				allIDs = append(allIDs, r.ID)
				wantResendable[r.ID] = o.resendable
				tr.notSent(r, sendFail{
					state:      runRefused,
					code:       "unprompted",
					prompt:     "unprompted",
					kept:       o.kept,
					resendable: o.resendable,
					lateAfter:  time.Now(),
				})
				synctest.Wait()
			}

			<-time.After(lateWordsMost + time.Second)
			synctest.Wait()

			counts := map[string]int{}
			for _, f := range drainRunFrames(c) {
				id, _ := f["id"].(string)
				counts[id]++
			}
			for _, id := range allIDs {
				if counts[id] != 1 {
					failMsg = fmt.Sprintf("run %s got %d refusal frames, want 1", id, counts[id])
					return
				}
			}

			tr.lateMu.Lock()
			lateID := tr.late.id
			tr.lateMu.Unlock()
			if lateID != "" {
				failMsg = fmt.Sprintf("t.late not cleared after expiry: %q", lateID)
				return
			}

			done := make(chan struct{})
			tr.ops <- func() {
				defer close(done)
				for id := range tr.refused {
					if !wantResendable[id] {
						failMsg = fmt.Sprintf("non-resendable run %s leaked in tr.refused", id)
						return
					}
				}
			}
			<-done
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
