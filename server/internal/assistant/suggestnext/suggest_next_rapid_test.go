package suggestnext

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestSuggestNextStateMachineProperties exercises arbitrary interleaved sequences of TurnEnded, ObserveSession
// (with native pending/cleared, native suggestion present/absent, eligible/ineligible flags), early/late explicit
// probe completion, early/late Hub fallback model completion, and Drop (turn start / clear) via rapid.
//
// Invariants checked after every step:
//  1. An explicit closeout proposal (proposed=true) is never discarded or overwritten by native arrival or fallback.
//  2. Once a native suggestion is observed for a turn, no non-proposed Hub fallback suggestion is published for that turn.
//  3. Clearing NativeSuggestionPending without a native suggestion triggers at most one Hub fallback model call per turn,
//     and never triggers when any eligibility rule is violated.
//  4. Drop cancels/clears the current turn's entry so stale completions never publish into a new turn.
func TestSuggestNextStateMachineProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var mu sync.Mutex
		var (
			turnSeq        int
			turnExplicit   string // explicit closeout text for current turn ("" if none)
			turnModelCalls int    // Hub model calls observed during current turn
			turnNativeSeen bool   // native Suggestion != "" observed during current turn
			turnPublished  []Reply

			probeBlockCh chan struct{} // when non-nil, readSuggestionItems blocks until closed
			probeWaiting chan struct{}
			modelBlockCh chan struct{} // when non-nil, model HTTP handler blocks until closed
			modelWaiting chan struct{}
		)

		var totalModelCalls atomic.Int32
		h, _ := newModelHost(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			totalModelCalls.Add(1)
			mu.Lock()
			turnModelCalls++
			blk := modelBlockCh
			wait := modelWaiting
			mu.Unlock()
			if wait != nil {
				select {
				case wait <- struct{}{}:
				default:
				}
			}
			if blk != nil {
				select {
				case <-blk:
				case <-r.Context().Done():
					w.WriteHeader(http.StatusRequestTimeout)
					return
				}
			}
			writeOpenAISSE(w, "Hub fallback suggestion")
		})

		h.HandleCalls(func(ctx context.Context, _, _ string, params any) (any, error) {
			mu.Lock()
			blk := probeBlockCh
			wait := probeWaiting
			exp := turnExplicit
			mu.Unlock()
			if wait != nil {
				select {
				case wait <- struct{}{}:
				default:
				}
			}
			if blk != nil {
				select {
				case <-blk:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if exp != "" {
				return dialogueItems("Done.\n<closeout status=\"done\">\nnext: " + exp + "\n</closeout>"), nil
			}
			return dialogueItems("Done."), nil
		})

		c := New(h)
		doneCh := make(chan string, 32)
		c.nextSug.done = func(_, _, text string) {
			select {
			case doneCh <- text:
			default:
			}
		}

		releaseGates := func() {
			mu.Lock()
			if probeBlockCh != nil {
				close(probeBlockCh)
				probeBlockCh = nil
			}
			if modelBlockCh != nil {
				close(modelBlockCh)
				modelBlockCh = nil
			}
			mu.Unlock()
		}
		defer releaseGates()

		waitQuiescent := func() {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				c.nextSug.mu.Lock()
				st := c.nextSug.m[[2]string{"mac", "cx1"}]
				busy := st != nil && (st.probingExplicit || st.cancel != nil || st.modelCancel != nil)
				c.nextSug.mu.Unlock()
				if !busy {
					return
				}
				select {
				case <-doneCh:
				case <-time.After(2 * time.Millisecond):
				}
			}
			rt.Fatalf("suggestnext state machine did not reach quiescence")
		}

		var (
			activeTurn           bool
			expectedExplicit     string
			turnEligibleAtClear  bool
			everClearedEligible  bool
			everHadModelPossible bool
			explicitSettled      bool
		)

		checkInvariants := func() {
			mu.Lock()
			calls := turnModelCalls
			nativeSeen := turnNativeSeen
			mu.Unlock()

			shown := c.Suggestions("mac")["cx1"]
			if shown.text != "" {
				turnPublished = append(turnPublished, shown)
			}
			// Invariant 1: Once an explicit proposal settled for this active turn, it is never overwritten or dropped until Drop/new TurnEnded.
			if activeTurn && explicitSettled && expectedExplicit != "" {
				if !shown.proposed || shown.text != expectedExplicit {
					rt.Fatalf("explicit proposal violated: got %+v, want proposed %q", shown, expectedExplicit)
				}
			}
			// Invariant 2: Once native suggestion arrived on this turn, no non-proposed Hub suggestion may be stored.
			if activeTurn && nativeSeen && shown.text != "" && !shown.proposed {
				rt.Fatalf("non-proposed Hub suggestion %q visible after native suggestion arrived", shown.text)
			}
			// Invariant 3: At most one Hub fallback model call per turn, and zero if never eligible.
			if calls > 1 {
				rt.Fatalf("Hub fallback model called %d times in one turn, want <= 1", calls)
			}
			if !everHadModelPossible && calls > 0 {
				rt.Fatalf("Hub fallback model called %d times when turn was never eligible for fallback", calls)
			}
		}

		steps := rapid.IntRange(4, 18).Draw(rt, "steps")
		for stepIdx := 0; stepIdx < steps; stepIdx++ {
			action := rapid.IntRange(0, 6).Draw(rt, "action")
			switch action {
			case 0: // TurnEnded (starts a new turn)
				releaseGates()
				waitQuiescent()
				c.Drop("mac", "cx1")

				hasExplicit := rapid.Bool().Draw(rt, "hasExplicit")
				pending := rapid.Bool().Draw(rt, "pending")
				hasNative := !pending && rapid.Bool().Draw(rt, "hasNative")
				eligible := rapid.Bool().Draw(rt, "eligible")
				holdProbe := rapid.Bool().Draw(rt, "holdProbe")
				holdModel := rapid.Bool().Draw(rt, "holdModel")

				mu.Lock()
				turnSeq++
				turnModelCalls = 0
				turnNativeSeen = hasNative
				turnPublished = nil
				if hasExplicit {
					turnExplicit = "Explicit next step"
				} else {
					turnExplicit = ""
				}
				if holdProbe {
					probeBlockCh = make(chan struct{})
					probeWaiting = make(chan struct{}, 4)
				} else {
					probeBlockCh = nil
					probeWaiting = nil
				}
				if holdModel {
					modelBlockCh = make(chan struct{})
					modelWaiting = make(chan struct{}, 4)
				} else {
					modelBlockCh = nil
					modelWaiting = nil
				}
				mu.Unlock()

				h.mu.Lock()
				h.watched = eligible
				h.suggestOn = eligible
				h.mu.Unlock()

				sess := codexSession()
				sess.Status = proto.StatusDone
				sess.SetNativeSuggestionPending(pending)
				if hasNative {
					sess.Suggestion = "Native hint"
				}

				started := c.TurnEnded("mac", sess)
				if !started {
					rt.Fatalf("eligible standalone TurnEnded returned false")
				}
				activeTurn = true
				expectedExplicit = turnExplicit
				explicitSettled = false
				everClearedEligible = false
				turnEligibleAtClear = eligible
				everHadModelPossible = eligible && !pending && !hasNative

				if holdProbe {
					select {
					case <-probeWaiting:
					case <-time.After(3 * time.Second):
						rt.Fatal("timed out waiting for held explicit probe")
					}
				} else if !holdModel {
					waitQuiescent()
					if expectedExplicit != "" {
						explicitSettled = true
					}
				}

			case 1: // ObserveSession with pending=true, Suggestion=""
				sess := codexSession()
				sess.Status = proto.StatusDone
				sess.SetNativeSuggestionPending(true)
				c.ObserveSession("mac", sess)

			case 2: // ObserveSession with native Suggestion arrived
				sess := codexSession()
				sess.Status = proto.StatusDone
				sess.Suggestion = "Native prediction"
				mu.Lock()
				turnNativeSeen = true
				mu.Unlock()
				c.ObserveSession("mac", sess)

			case 3: // ObserveSession with pending cleared & empty Suggestion (eligible or ineligible)
				ineligKind := rapid.IntRange(0, 8).Draw(rt, "ineligKind")
				sess := codexSession()
				sess.Status = proto.StatusDone
				sess.SetNativeSuggestionPending(false)
				sess.Suggestion = ""
				allowModel := true
				switch ineligKind {
				case 0: // fully eligible
					h.mu.Lock()
					h.watched = true
					h.suggestOn = true
					h.mu.Unlock()
				case 1:
					sess.PendingInteractions = 1
					allowModel = false
				case 2:
					sess.Starting = true
					allowModel = false
				case 3:
					sess.TurnError = "boom"
					allowModel = false
				case 4:
					sess.Agent = "claude"
					sess.PaneID = "p1"
					allowModel = false
				case 5:
					sess.WokeByTask = true
					allowModel = false
				case 6:
					sess.IsSubagent = true
					allowModel = false
				case 7:
					h.mu.Lock()
					h.watched = false
					h.mu.Unlock()
					allowModel = false
				case 8:
					h.mu.Lock()
					h.suggestOn = false
					h.mu.Unlock()
					allowModel = false
				}
				if activeTurn && allowModel && !everClearedEligible {
					everClearedEligible = true
					everHadModelPossible = true
					turnEligibleAtClear = true
				}
				c.ObserveSession("mac", sess)

			case 4: // Release blocked explicit probe
				mu.Lock()
				if probeBlockCh != nil {
					close(probeBlockCh)
					probeBlockCh = nil
				}
				mu.Unlock()
				mu.Lock()
				modelBlocked := modelBlockCh != nil
				mu.Unlock()
				if !modelBlocked {
					waitQuiescent()
					if activeTurn && expectedExplicit != "" {
						explicitSettled = true
					}
				}

			case 5: // Release blocked Hub fallback model
				mu.Lock()
				if modelBlockCh != nil {
					close(modelBlockCh)
					modelBlockCh = nil
				}
				probeBlocked := probeBlockCh != nil
				mu.Unlock()
				if !probeBlocked {
					waitQuiescent()
					if activeTurn && expectedExplicit != "" {
						explicitSettled = true
					}
				}

			case 6: // Drop (new turn started / clear)
				c.Drop("mac", "cx1")
				activeTurn = false
				expectedExplicit = ""
				explicitSettled = false
				releaseGates()
				waitQuiescent()
				if len(c.Suggestions("mac")) != 0 {
					rt.Fatalf("suggestions non-empty after Drop: %+v", c.Suggestions("mac"))
				}
			}

			_ = turnEligibleAtClear
			checkInvariants()
		}

		// Drain everything cleanly at end of sequence and re-check final invariants.
		releaseGates()
		waitQuiescent()
		if activeTurn && expectedExplicit != "" {
			explicitSettled = true
		}
		checkInvariants()
	})
}
