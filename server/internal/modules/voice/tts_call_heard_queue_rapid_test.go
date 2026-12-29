package voice

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

func TestTTSMultiTurnHeardQueueProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nTurns := rapid.IntRange(1, 5).Draw(rt, "nTurns")
		doneCount := rapid.IntRange(0, nTurns).Draw(rt, "doneCount")
		cancelBeforeCut := rapid.Bool().Draw(rt, "cancelBeforeCut")
		dursMs := make([]int, nTurns)
		totalMs := 0
		for i := range nTurns {
			d := rapid.IntRange(2, 8).Draw(rt, fmt.Sprintf("dur_%d", i)) * 100 // 200ms..800ms
			dursMs[i] = d
			totalMs += d
		}
		cutMs := rapid.IntRange(0, totalMs+200).Draw(rt, "cutMs")

		var failMsg string
		synctest.Test(t, func(t *testing.T) {
			c, up, buf := heardConversation(t, pipelineWire{})
			b := newTTSBridge(ttsBridgeConfig{})
			defer b.Close()
			c.tts = b

			t0 := time.Now()
			cursor := t0
			turns := make([]*ttsCallTurn, nTurns)
			for i := range nTurns {
				dur := time.Duration(dursMs[i]) * time.Millisecond
				half := dur / 2
				cursor = cursor.Add(dur)
				turns[i] = &ttsCallTurn{
					gen:     uint64(i + 1),
					replyID: fmt.Sprintf("r%d", i),
					voiced:  true,
					sent:    dur,
					playEnd: cursor,
					pieces: []ttsPieceEnd{
						{text: fmt.Sprintf("a%d", i), end: half},
						{text: fmt.Sprintf("b%d", i), end: dur},
					},
				}
			}

			c.mu.Lock()
			c.ttsTurns = append([]*ttsCallTurn(nil), turns...)
			c.mu.Unlock()

			for i := range doneCount {
				c.onTTSDone(uint64(i+1), false, nil)
			}

			if cancelBeforeCut {
				c.mu.Lock()
				c.cancelTTSLocked(false)
				c.tellHeardLocked(t0.Add(time.Duration(cutMs) * time.Millisecond))
				c.mu.Unlock()
				if heard := up.ofType("pipeline.heard"); len(heard) != 0 {
					failMsg = fmt.Sprintf("after cancelTTSLocked, tellHeardLocked emitted stale frames: %v", heard)
				}
				return
			}

			cutAt := t0.Add(time.Duration(cutMs) * time.Millisecond)
			c.mu.Lock()
			c.tellHeardLocked(cutAt)
			c.mu.Unlock()

			if strings.Contains(buf.String(), "cut after -") {
				failMsg = fmt.Sprintf("negative played duration logged: %s", buf.String())
				return
			}

			// Compute expected reported turns: all finished turns with cutAt < playEnd, plus all still-active turns.
			type wantEntry struct{ id, text string }
			var want []wantEntry
			for i, tr := range turns {
				if i < doneCount && !cutAt.Before(tr.playEnd) {
					continue
				}
				played := max(0, tr.sent-max(0, tr.playEnd.Sub(cutAt)))
				var parts []string
				for _, p := range tr.pieces {
					if p.end > played {
						break
					}
					parts = append(parts, p.text)
				}
				want = append(want, wantEntry{id: tr.replyID, text: strings.Join(parts, " ")})
			}

			got := up.ofType("pipeline.heard")
			if len(got) != len(want) {
				failMsg = fmt.Sprintf("nTurns=%d done=%d cutMs=%d: got %d frames (%v), want %d (%v)",
					nTurns, doneCount, cutMs, len(got), got, len(want), want)
				return
			}
			for i, w := range want {
				if got[i]["id"] != w.id || got[i]["text"] != w.text {
					failMsg = fmt.Sprintf("frame[%d] = %v, want {id:%q text:%q}", i, got[i], w.id, w.text)
					return
				}
			}
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
