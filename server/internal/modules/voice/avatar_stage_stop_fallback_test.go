package voice

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAvatarStopCancelsInFlightDialOnPause(t *testing.T) {
	fake := newFakeAvatar()
	fake.block = make(chan struct{})
	t.Cleanup(func() { close(fake.block) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pl := &Plugin{avatarDial: fake.dial}
	c := &conversation{
		pl:      pl,
		ctx:     ctx,
		cancel:  cancel,
		out:     make(chan outFrame, 32),
		version: 2,
		outRate: 24000,
		av:      &avatarStage{},
	}

	c.mu.Lock()
	c.avatarBeginLocked()
	c.mu.Unlock()

	waitForWithin(t, 5*time.Second, "avatar dial started", func() bool {
		return fake.dialCount() == 1
	})

	// Pausing the call stops the avatar via avatarStopLocked(avatarPaused, false) without calling a.cancel beforehand.
	c.mu.Lock()
	c.avatarStopLocked(avatarPaused, false)
	c.mu.Unlock()

	waitForWithin(t, 2*time.Second, "avatarStopLocked cancelled in-flight dial", func() bool {
		return fake.cancelledCount() == 1
	})
}

func TestAvatarFallbackSpeakDirectUpdatesTTSSentAndPlayEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, _ := heardConversation(t, pipelineWire{})
		c.av = &avatarStage{}
		now := time.Now()

		// Two 500ms chunks at 24 kHz mono PCM16 (24000 samples * 2 bytes = 48000 bytes/s -> 24000 bytes per 500ms).
		halfSec := make([]byte, 24000)
		tt := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-fb-1",
			startedAt: now,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "First half.", end: 500 * time.Millisecond},
				{text: "Second half.", end: time.Second},
			},
		}
		at := &avatarTurn{
			tts:  1,
			held: [][]byte{halfSec, halfSec},
		}

		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{tt}
		c.avatarFallBack(now, at, "voice instead")
		gotSent, gotPlayEnd, paceEnd := tt.sent, tt.playEnd, c.pace.playEnd
		c.mu.Unlock()

		if gotSent != time.Second {
			t.Fatalf("after fallback: tt.sent = %v, want 1s", gotSent)
		}
		if !gotPlayEnd.Equal(paceEnd) || !gotPlayEnd.Equal(now.Add(time.Second)) {
			t.Fatalf("after fallback: tt.playEnd = %v (pace=%v), want %v", gotPlayEnd, paceEnd, now.Add(time.Second))
		}

		// After 600ms of playback, interrupting must report the first 500ms piece as heard.
		<-time.After(600 * time.Millisecond)
		c.mu.Lock()
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()

		heard := up.ofType("pipeline.heard")
		if len(heard) != 1 {
			t.Fatalf("pipeline.heard frames = %d, want 1 (%v)", len(heard), heard)
		}
		if heard[0]["id"] != "pipe-fb-1" || heard[0]["text"] != "First half." {
			t.Fatalf("pipeline.heard = %v, want id=pipe-fb-1 text=%q", heard[0], "First half.")
		}
	})
}

func TestAvatarFallbackAfterOnTTSDoneReportsHeard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, _ := heardConversation(t, pipelineWire{})
		link := &fakeAvatarSession{ops: make(chan fakeOp, 64)}
		send := newAvatarSender(link, avatarEvents{}, func(string, ...any) {})
		c.av = &avatarStage{state: avatarLive, send: send, link: link}
		defer func() {
			c.mu.Lock()
			c.avatarStopLocked("", false)
			c.mu.Unlock()
			<-send.done
		}()

		now := time.Now()
		halfSec := make([]byte, 24000)
		tt := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-short-1",
			startedAt: now,
			routed:    true,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "First half.", end: 500 * time.Millisecond},
				{text: "Second half.", end: time.Second},
			},
		}

		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{tt}
		if !c.avatarPush(1, halfSec, now) || !c.avatarPush(1, halfSec, now) {
			c.mu.Unlock()
			t.Fatal("avatarPush returned false on live avatar")
		}
		c.mu.Unlock()

		// Synthesis finishes before the avatar answers or times out.
		c.onTTSDone(1, false, nil)

		c.mu.Lock()
		if len(c.ttsTurns) != 0 {
			c.mu.Unlock()
			t.Fatalf("ttsTurns len = %d after onTTSDone, want 0", len(c.ttsTurns))
		}
		c.avatarClear(now, true)
		gotAvatar, gotSent, gotPlayEnd, replyOpen := tt.avatar, tt.sent, tt.playEnd, c.replyOpen
		c.mu.Unlock()

		if gotAvatar {
			t.Fatal("tt.avatar = true after fallback, want false")
		}
		if gotSent != time.Second {
			t.Fatalf("tt.sent = %v, want 1s", gotSent)
		}
		if !gotPlayEnd.Equal(now.Add(time.Second)) {
			t.Fatalf("tt.playEnd = %v, want %v", gotPlayEnd, now.Add(time.Second))
		}
		if replyOpen {
			t.Fatal("replyOpen = true after completed turn fallback, want false")
		}

		<-time.After(600 * time.Millisecond)
		c.mu.Lock()
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()

		heard := up.ofType("pipeline.heard")
		if len(heard) != 1 {
			t.Fatalf("pipeline.heard frames = %d, want 1 (%v)", len(heard), heard)
		}
		if heard[0]["id"] != "pipe-short-1" || heard[0]["text"] != "First half." {
			t.Fatalf("pipeline.heard = %v, want id=pipe-short-1 text=%q", heard[0], "First half.")
		}
	})
}

func TestAvatarFallbackAfterMultipleOnTTSDoneReportsAllTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, buf := heardConversation(t, pipelineWire{})
		link := &fakeAvatarSession{ops: make(chan fakeOp, 64)}
		send := newAvatarSender(link, avatarEvents{}, func(string, ...any) {})
		c.av = &avatarStage{state: avatarLive, send: send, link: link}
		defer func() {
			c.mu.Lock()
			c.avatarStopLocked("", false)
			c.mu.Unlock()
			<-send.done
		}()

		now := time.Now()
		halfSec := make([]byte, 24000)
		tt1 := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-m1",
			startedAt: now,
			routed:    true,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "One A.", end: 500 * time.Millisecond},
				{text: "One B.", end: time.Second},
			},
		}
		tt2 := &ttsCallTurn{
			gen:       2,
			replyID:   "pipe-m2",
			startedAt: now,
			routed:    true,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "Two A.", end: 500 * time.Millisecond},
				{text: "Two B.", end: time.Second},
			},
		}

		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{tt1, tt2}
		if !c.avatarPush(1, halfSec, now) || !c.avatarPush(1, halfSec, now) {
			c.mu.Unlock()
			t.Fatal("avatarPush turn 1 returned false")
		}
		if !c.avatarPush(2, halfSec, now) || !c.avatarPush(2, halfSec, now) {
			c.mu.Unlock()
			t.Fatal("avatarPush turn 2 returned false")
		}
		c.mu.Unlock()

		// Both turns finish synthesis before fallback; onTTSDone pops both before fallback sets playEnd.
		c.onTTSDone(1, false, nil)
		c.onTTSDone(2, false, nil)

		c.mu.Lock()
		c.avatarClear(now, true)
		c.mu.Unlock()

		<-time.After(600 * time.Millisecond)
		c.mu.Lock()
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()

		heard := up.ofType("pipeline.heard")
		if len(heard) != 2 {
			t.Fatalf("pipeline.heard frames = %d, want 2 (%v)", len(heard), heard)
		}
		if heard[0]["id"] != "pipe-m1" || heard[0]["text"] != "One A." {
			t.Fatalf("heard[0] = %v, want id=pipe-m1 text=%q", heard[0], "One A.")
		}
		if heard[1]["id"] != "pipe-m2" || heard[1]["text"] != "" {
			t.Fatalf("heard[1] = %v, want id=pipe-m2 text=%q", heard[1], "")
		}
		if strings.Contains(buf.String(), "cut after -") {
			t.Fatalf("log reported negative played duration: %s", buf.String())
		}
	})
}

func TestAvatarCompletedTurnCutAndCancelCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, buf := heardConversation(t, pipelineWire{})
		b := newTTSBridge(ttsBridgeConfig{})
		defer b.Close()
		c.tts = b

		link := &fakeAvatarSession{ops: make(chan fakeOp, 64)}
		send := newAvatarSender(link, avatarEvents{}, func(string, ...any) {})
		c.av = &avatarStage{state: avatarLive, send: send, link: link}
		defer func() {
			c.mu.Lock()
			c.avatarStopLocked("", false)
			c.mu.Unlock()
			<-send.done
		}()

		now := time.Now()
		halfSec := make([]byte, 24000)

		// Case 1: completed turn cut while still queued at the avatar (no fallback).
		tt1 := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-av-cut",
			startedAt: now,
			routed:    true,
			avatar:    true,
			pieces:    []ttsPieceEnd{{text: "Avatar line.", end: 500 * time.Millisecond}},
		}
		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{tt1}
		if !c.avatarPush(1, halfSec, now) {
			c.mu.Unlock()
			t.Fatal("avatarPush turn 1 returned false")
		}
		c.mu.Unlock()
		c.onTTSDone(1, false, nil)

		c.mu.Lock()
		c.tellHeardLocked(now)
		c.cancelTTSLocked(true)
		c.mu.Unlock()

		if heard := up.ofType("pipeline.heard"); len(heard) != 0 {
			t.Fatalf("avatar-cut turn emitted pipeline.heard: %v", heard)
		}
		if !strings.Contains(buf.String(), "reply pipe-av-cut cut: what of it was heard cannot be told to the service") {
			t.Fatalf("missing avatar-cut log: %q", buf.String())
		}

		// Case 2: completed turn falls back, then cancelTTSLocked(false) clears pending fallback turns.
		tt2 := &ttsCallTurn{
			gen:       2,
			replyID:   "pipe-fb-stale",
			startedAt: now,
			routed:    true,
			avatar:    true,
			pieces:    []ttsPieceEnd{{text: "Stale fallback.", end: 500 * time.Millisecond}},
		}
		c.mu.Lock()
		c.av.clearing = 0 // allow immediate push on the fake session
		c.ttsTurns = []*ttsCallTurn{tt2}
		if !c.avatarPush(2, halfSec, now) {
			c.mu.Unlock()
			t.Fatal("avatarPush turn 2 returned false")
		}
		c.mu.Unlock()
		c.onTTSDone(2, false, nil)

		c.mu.Lock()
		c.avatarClear(now, true)
		c.cancelTTSLocked(false)
		c.tellHeardLocked(now.Add(200 * time.Millisecond))
		c.mu.Unlock()

		if heard := up.ofType("pipeline.heard"); len(heard) != 0 {
			t.Fatalf("stale fallback turn survived cancelTTSLocked: %v", heard)
		}
	})
}

func TestAvatarFallbackDroppedPCMExcludedFromHeard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, buf := heardConversation(t, pipelineWire{})
		c.version = 2
		c.av = &avatarStage{}
		// Room for reply{start} plus only the first PCM chunk; the second chunk drops.
		c.out = make(chan outFrame, 2)
		now := time.Now()

		halfSec := make([]byte, 24000)
		tt := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-drop-1",
			startedAt: now,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "First half.", end: 500 * time.Millisecond},
				{text: "Second half.", end: time.Second},
			},
		}
		at := &avatarTurn{tts: 1, held: [][]byte{halfSec, halfSec}}

		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{tt}
		c.avatarFallBack(now, at, "voice instead")
		gotSent, gotPlayEnd, paceEnd, voiced := tt.sent, tt.playEnd, c.pace.playEnd, tt.voiced
		c.mu.Unlock()

		if !voiced {
			t.Fatal("tt.voiced = false after first chunk was queued, want true")
		}
		if gotSent != 500*time.Millisecond {
			t.Fatalf("tt.sent = %v, want 500ms (dropped chunk excluded)", gotSent)
		}
		if !gotPlayEnd.Equal(paceEnd) || !gotPlayEnd.Equal(now.Add(500*time.Millisecond)) {
			t.Fatalf("tt.playEnd = %v (pace=%v), want %v", gotPlayEnd, paceEnd, now.Add(500*time.Millisecond))
		}
		if !strings.Contains(buf.String(), "of voice dropped") {
			t.Fatalf("expected drop log, got %q", buf.String())
		}

		// Even after 1200ms, the dropped second chunk must never be reported as heard.
		<-time.After(1200 * time.Millisecond)
		c.mu.Lock()
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()

		heard := up.ofType("pipeline.heard")
		if len(heard) != 1 || heard[0]["id"] != "pipe-drop-1" || heard[0]["text"] != "First half." {
			t.Fatalf("pipeline.heard = %v, want single pipe-drop-1 with %q", heard, "First half.")
		}

		// All held PCM dropped (only reply{start} fits): sent, playEnd, pace, and voiced stay untouched.
		c2, up2, _ := heardConversation(t, pipelineWire{})
		c2.version = 2
		c2.av = &avatarStage{}
		c2.out = make(chan outFrame, 1)
		now2 := time.Now()
		tt2 := &ttsCallTurn{
			gen:       2,
			replyID:   "pipe-drop-all",
			startedAt: now2,
			avatar:    true,
			pieces:    []ttsPieceEnd{{text: "Never sent.", end: 500 * time.Millisecond}},
		}
		c2.mu.Lock()
		c2.ttsTurns = []*ttsCallTurn{tt2}
		c2.avatarFallBack(now2, &avatarTurn{tts: 2, held: [][]byte{halfSec}}, "voice instead")
		sent2, playEnd2, paceEnd2, voiced2 := tt2.sent, tt2.playEnd, c2.pace.playEnd, tt2.voiced
		c2.mu.Unlock()

		if voiced2 || sent2 != 0 || !playEnd2.IsZero() || !paceEnd2.IsZero() {
			t.Fatalf("all-dropped fallback mutated state: voiced=%v sent=%v playEnd=%v paceEnd=%v", voiced2, sent2, playEnd2, paceEnd2)
		}

		<-time.After(time.Second)
		c2.mu.Lock()
		c2.tellHeardLocked(time.Now())
		c2.mu.Unlock()

		heard2 := up2.ofType("pipeline.heard")
		if len(heard2) != 1 || heard2[0]["id"] != "pipe-drop-all" || heard2[0]["text"] != "" {
			t.Fatalf("pipeline.heard = %v, want single pipe-drop-all with empty text", heard2)
		}
	})
}

func TestAvatarFallbackActiveTurnsCompletedLaterReportAllHeard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, buf := heardConversation(t, pipelineWire{})
		link := &fakeAvatarSession{ops: make(chan fakeOp, 64)}
		send := newAvatarSender(link, avatarEvents{}, func(string, ...any) {})
		c.av = &avatarStage{state: avatarLive, send: send, link: link}
		defer func() {
			c.mu.Lock()
			c.avatarStopLocked("", false)
			c.mu.Unlock()
			<-send.done
		}()

		now := time.Now()
		halfSec := make([]byte, 24000)
		tt1 := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-a1",
			startedAt: now,
			routed:    true,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "One A.", end: 500 * time.Millisecond},
				{text: "One B.", end: time.Second},
			},
		}
		tt2 := &ttsCallTurn{
			gen:       2,
			replyID:   "pipe-a2",
			startedAt: now,
			routed:    true,
			avatar:    true,
			pieces: []ttsPieceEnd{
				{text: "Two A.", end: 500 * time.Millisecond},
				{text: "Two B.", end: time.Second},
			},
		}

		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{tt1, tt2}
		if !c.avatarPush(1, halfSec, now) || !c.avatarPush(1, halfSec, now) {
			c.mu.Unlock()
			t.Fatal("avatarPush turn 1 returned false")
		}
		if !c.avatarPush(2, halfSec, now) || !c.avatarPush(2, halfSec, now) {
			c.mu.Unlock()
			t.Fatal("avatarPush turn 2 returned false")
		}
		// Fallback while both turns are still active.
		c.avatarClear(now, true)
		c.mu.Unlock()

		// Both turns finish synthesis while their replayed audio is still playing.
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
		if heard[0]["id"] != "pipe-a1" || heard[0]["text"] != "One A." {
			t.Fatalf("heard[0] = %v, want id=pipe-a1 text=%q", heard[0], "One A.")
		}
		if heard[1]["id"] != "pipe-a2" || heard[1]["text"] != "" {
			t.Fatalf("heard[1] = %v, want id=pipe-a2 text=%q", heard[1], "")
		}
		if strings.Contains(buf.String(), "cut after -") {
			t.Fatalf("log reported negative played duration: %s", buf.String())
		}
	})
}
