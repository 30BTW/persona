package voice

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTTSMultiTurnHeardQueueAndNonNegativePlayed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, buf := heardConversation(t, pipelineWire{})
		b := newTTSBridge(ttsBridgeConfig{})
		defer b.Close()
		c.tts = b

		t0 := time.Now()
		turn1 := &ttsCallTurn{
			gen:     1,
			replyID: "pipe-1",
			voiced:  true,
			sent:    time.Second,
			playEnd: t0.Add(time.Second),
			pieces: []ttsPieceEnd{
				{text: "One.", end: 500 * time.Millisecond},
				{text: "Two.", end: time.Second},
			},
		}
		turn2 := &ttsCallTurn{
			gen:     2,
			replyID: "pipe-2",
			voiced:  true,
			sent:    time.Second,
			playEnd: t0.Add(2 * time.Second),
			pieces: []ttsPieceEnd{
				{text: "Three.", end: 500 * time.Millisecond},
				{text: "Four.", end: time.Second},
			},
		}

		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{turn1, turn2}
		c.mu.Unlock()

		// Both turns finish synthesis while turn1 is still playing out on the client.
		c.onTTSDone(1, false, nil)
		c.onTTSDone(2, false, nil)

		<-time.After(600 * time.Millisecond)
		c.mu.Lock()
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()

		heard := up.ofType("pipeline.heard")
		if len(heard) != 2 {
			t.Fatalf("pipeline.heard frames = %d, want 2 (%v)", len(heard), heard)
		}
		if heard[0]["id"] != "pipe-1" || heard[0]["text"] != "One." {
			t.Fatalf("heard[0] = %v, want id=pipe-1 text=%q", heard[0], "One.")
		}
		if heard[1]["id"] != "pipe-2" || heard[1]["text"] != "" {
			t.Fatalf("heard[1] = %v, want id=pipe-2 text=%q", heard[1], "")
		}
		if strings.Contains(buf.String(), "cut after -") {
			t.Fatalf("log reported negative played duration: %s", buf.String())
		}
	})
}

func TestTTSCancelClearsPendingDoneTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, _ := heardConversation(t, pipelineWire{})
		b := newTTSBridge(ttsBridgeConfig{})
		defer b.Close()
		c.tts = b

		t0 := time.Now()
		turn1 := &ttsCallTurn{
			gen:     1,
			replyID: "pipe-stale",
			voiced:  true,
			sent:    2 * time.Second,
			playEnd: t0.Add(2 * time.Second),
			pieces:  []ttsPieceEnd{{text: "Stale.", end: time.Second}},
		}
		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{turn1}
		c.mu.Unlock()

		c.onTTSDone(1, false, nil)

		// Pause or upstream reconnect cancels TTS without calling tellHeardLocked.
		c.mu.Lock()
		c.cancelTTSLocked(false)
		c.tellHeardLocked(t0.Add(200 * time.Millisecond))
		c.mu.Unlock()

		if heard := up.ofType("pipeline.heard"); len(heard) != 0 {
			t.Fatalf("stale ttsDone survived cancelTTSLocked: %v", heard)
		}
	})
}

func TestTTSDonePrunesAlreadyPlayedTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, _ := heardConversation(t, pipelineWire{})
		b := newTTSBridge(ttsBridgeConfig{})
		defer b.Close()
		c.tts = b

		t0 := time.Now()
		oldTurn := &ttsCallTurn{
			gen:     1,
			replyID: "pipe-old",
			voiced:  true,
			sent:    200 * time.Millisecond,
			playEnd: t0.Add(200 * time.Millisecond),
			pieces:  []ttsPieceEnd{{text: "Old.", end: 200 * time.Millisecond}},
		}
		newTurn := &ttsCallTurn{
			gen:     2,
			replyID: "pipe-new",
			voiced:  true,
			sent:    time.Second,
			playEnd: t0.Add(1500 * time.Millisecond),
			pieces: []ttsPieceEnd{
				{text: "Part A.", end: 200 * time.Millisecond},
				{text: "Part B.", end: time.Second},
			},
		}
		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{oldTurn, newTurn}
		c.mu.Unlock()

		c.onTTSDone(1, false, nil)
		<-time.After(500 * time.Millisecond)
		c.onTTSDone(2, false, nil)

		<-time.After(200 * time.Millisecond) // now = t0 + 700ms (200ms into newTurn)
		c.mu.Lock()
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()

		heard := up.ofType("pipeline.heard")
		if len(heard) != 1 || heard[0]["id"] != "pipe-new" || heard[0]["text"] != "Part A." {
			t.Fatalf("pipeline.heard = %v, want single pipe-new with %q", heard, "Part A.")
		}
	})
}
