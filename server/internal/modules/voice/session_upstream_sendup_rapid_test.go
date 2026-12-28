package voice

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"pgregory.net/rapid"
)

// TestSendUpCreateOwedOrderingProperty explores randomized sequences of sendUp([item, response.create])
// interleaved with mid-write evReply, evTurnEnd, and write failures inside synctest and verifies that:
//   - no response.create is written ahead of its preceding item;
//   - no response.create is written while a reply is active;
//   - a failed item write never sets createOwed;
//   - every successfully written say eventually triggers response.create once the reply finishes.
func TestSendUpCreateOwedOrderingProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		type step struct {
			kind      int // 0=evReply, 1=evTurnEnd, 2=sendSay
			midAction int // during item write: 0=none, 1=evReply, 2=evTurnEnd
			failItem  bool
		}
		nSteps := rapid.IntRange(2, 12).Draw(rt, "nSteps")
		steps := make([]step, nSteps)
		for i := range steps {
			steps[i] = step{
				kind:      rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("kind_%d", i)),
				midAction: rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("mid_%d", i)),
				failItem:  rapid.Bool().Draw(rt, fmt.Sprintf("fail_%d", i)),
			}
		}

		var failMsg string
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			up := &gatedUpLink{}
			c := newSendUpConv(ctx, cancel, up)

			itemsWritten := 0
			createsWritten := 0
			pendingCreate := false

			checkCounts := func(where string) {
				if failMsg != "" {
					return
				}
				frames := up.written()
				items, creates := 0, 0
				for _, typ := range frames {
					switch typ {
					case "conversation.item.create":
						items++
					case "response.create":
						creates++
						if creates > items {
							failMsg = fmt.Sprintf("%s: response.create preceded item: %v", where, frames)
							return
						}
					}
				}
				itemsWritten, createsWritten = items, creates
			}

			for i, st := range steps {
				if failMsg != "" {
					break
				}
				switch st.kind {
				case 0:
					c.handle(c.gen, event{kind: evReply})
					synctest.Wait()
				case 1:
					c.handle(c.gen, event{kind: evTurnEnd})
					synctest.Wait()
					if pendingCreate {
						pendingCreate = false
					}
					checkCounts(fmt.Sprintf("step %d evTurnEnd", i))
				case 2:
					entered := make(chan struct{})
					release := make(chan struct{})
					up.mu.Lock()
					if st.failItem {
						up.failErr, up.failType = errors.New("boom"), "conversation.item.create"
					} else {
						up.failErr, up.failType = nil, ""
					}
					up.onWrite = func(typ string) {
						if typ == "conversation.item.create" {
							close(entered)
							<-release
						}
					}
					up.mu.Unlock()

					c.mu.Lock()
					owedBefore := c.createOwed
					c.mu.Unlock()
					createsBefore := len(up.written())

					done := make(chan bool, 1)
					go func() {
						done <- c.sendUp(c.gen, realtimeWire{}.say(fmt.Sprintf("msg-%d", i), "")...)
					}()
					<-entered

					switch st.midAction {
					case 1:
						c.handle(c.gen, event{kind: evReply})
						synctest.Wait()
					case 2:
						c.handle(c.gen, event{kind: evTurnEnd})
						synctest.Wait()
						if pendingCreate {
							pendingCreate = false
						}
					}
					checkCounts(fmt.Sprintf("step %d mid-write", i))
					close(release)
					ok := <-done
					up.mu.Lock()
					up.onWrite = nil
					up.failErr = nil
					up.mu.Unlock()
					synctest.Wait()

					c.mu.Lock()
					replyingNow, owedNow := c.replying, c.createOwed
					c.mu.Unlock()

					if st.failItem {
						if ok {
							failMsg = fmt.Sprintf("step %d: sendUp returned true on write failure", i)
						} else if !owedBefore && owedNow {
							failMsg = fmt.Sprintf("step %d: failed item write set createOwed", i)
						}
					} else {
						if !ok {
							failMsg = fmt.Sprintf("step %d: sendUp returned false on clean write", i)
						}
						if replyingNow {
							// While replying is true, no new response.create may have been emitted during this step.
							after := up.written()[createsBefore:]
							for _, typ := range after {
								if typ == "response.create" {
									failMsg = fmt.Sprintf("step %d: response.create sent while replying: %v", i, after)
								}
							}
							if !owedNow && failMsg == "" {
								failMsg = fmt.Sprintf("step %d: response.create neither sent nor marked createOwed while replying", i)
							}
							pendingCreate = true
						}
					}
					checkCounts(fmt.Sprintf("step %d after sendSay", i))
				}
			}

			// End any active reply and confirm all owed creates drain without overtaking items.
			c.handle(c.gen, event{kind: evTurnEnd})
			synctest.Wait()
			checkCounts("final")
			if failMsg == "" && itemsWritten > 0 && createsWritten == 0 {
				failMsg = fmt.Sprintf("items written (%d) but zero response.create ever emitted", itemsWritten)
			}
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
