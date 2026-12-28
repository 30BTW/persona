package voice

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestAvatarStopAndFallbackHeardProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Property 1: avatarStopLocked always cancels an active dial context regardless of reason/flush.
		reason := rapid.SampledFrom([]string{"", avatarPaused, avatarLost}).Draw(rt, "reason")
		flush := rapid.Bool().Draw(rt, "flush")

		dialCtx, dialCancel := context.WithCancel(context.Background())
		c := &conversation{
			ctx:     context.Background(),
			out:     make(chan outFrame, 64),
			version: 2,
			outRate: 24000,
			av: &avatarStage{
				session: 1,
				dialing: true,
				cancel:  dialCancel,
			},
		}
		c.mu.Lock()
		c.avatarStopLocked(reason, flush)
		stillCancel := c.av.cancel != nil
		stillDialing := c.av.dialing
		c.mu.Unlock()

		if dialCtx.Err() != context.Canceled {
			rt.Fatalf("avatarStopLocked(reason=%q, flush=%v) did not cancel dial context: err=%v", reason, flush, dialCtx.Err())
		}
		if stillCancel || stillDialing {
			rt.Fatalf("avatarStopLocked left dialing=%v cancelNonNil=%v", stillDialing, stillCancel)
		}

		// Property 2: avatarFallBack via speakDirectLocked tracks tt.sent/tt.playEnd accurately for tellHeardLocked.
		nChunks := rapid.IntRange(1, 5).Draw(rt, "nChunks")
		chunkMs := make([]int, nChunks)
		held := make([][]byte, nChunks)
		pieces := make([]ttsPieceEnd, nChunks)
		var totalDur time.Duration
		for i := range nChunks {
			ms := rapid.IntRange(2, 10).Draw(rt, fmt.Sprintf("chunk_%d", i)) * 20 // 40ms..200ms in 20ms steps
			chunkMs[i] = ms
			// 24 kHz mono PCM16: 48 bytes per ms.
			held[i] = make([]byte, ms*48)
			totalDur += time.Duration(ms) * time.Millisecond
			pieces[i] = ttsPieceEnd{text: fmt.Sprintf("p%d", i), end: totalDur}
		}
		cutMs := rapid.IntRange(0, int(totalDur/time.Millisecond)+40).Draw(rt, "cutMs")

		c2, up, _ := heardConversation(t, pipelineWire{})
		c2.av = &avatarStage{}
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		tt := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-prop",
			startedAt: base,
			avatar:    true,
			pieces:    pieces,
		}
		at := &avatarTurn{tts: 1, held: held}

		c2.mu.Lock()
		c2.ttsTurns = []*ttsCallTurn{tt}
		c2.avatarFallBack(base, at, "voice instead")
		gotSent, gotPlayEnd, paceEnd := tt.sent, tt.playEnd, c2.pace.playEnd
		c2.tellHeardLocked(base.Add(time.Duration(cutMs) * time.Millisecond))
		c2.mu.Unlock()

		if gotSent != totalDur {
			rt.Fatalf("tt.sent = %v, want %v", gotSent, totalDur)
		}
		if !gotPlayEnd.Equal(paceEnd) || !gotPlayEnd.Equal(base.Add(totalDur)) {
			rt.Fatalf("tt.playEnd = %v (pace=%v), want %v", gotPlayEnd, paceEnd, base.Add(totalDur))
		}

		// Compute expected heard text for elapsed cutMs.
		played := min(totalDur, time.Duration(cutMs)*time.Millisecond)
		var wantParts []string
		for _, p := range pieces {
			if p.end > played {
				break
			}
			wantParts = append(wantParts, p.text)
		}
		wantText := strings.Join(wantParts, " ")
		frames := up.ofType("pipeline.heard")
		if len(frames) != 1 || frames[0]["text"] != wantText {
			rt.Fatalf("cutMs=%d total=%v: pipeline.heard=%v, want text=%q", cutMs, totalDur, frames, wantText)
		}

		// Property 3: completed TTS turns (onTTSDone before avatarFallBack) stay reachable across single or
		// multiple queued turns and emit exact heard prefixes for every turn still playing at cut time.
		nTurns := rapid.IntRange(1, 3).Draw(rt, "nCompletedTurns")
		c3, up3, buf3 := heardConversation(t, pipelineWire{})
		link3 := &fakeAvatarSession{ops: make(chan fakeOp, 256)}
		send3 := newAvatarSender(link3, avatarEvents{}, func(string, ...any) {})
		c3.av = &avatarStage{state: avatarLive, send: send3, link: link3}
		defer func() {
			c3.mu.Lock()
			c3.avatarStopLocked("", false)
			c3.mu.Unlock()
			<-send3.done
		}()

		type turnSpec struct {
			id     string
			dur    time.Duration
			endAt  time.Duration
			pieces []ttsPieceEnd
		}
		specs := make([]turnSpec, nTurns)
		turns := make([]*ttsCallTurn, nTurns)
		var cumDur time.Duration
		for k := range nTurns {
			m := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("t%d_chunks", k))
			var dur time.Duration
			pcs := make([]ttsPieceEnd, m)
			chunks := make([][]byte, m)
			for j := range m {
				ms := rapid.IntRange(2, 6).Draw(rt, fmt.Sprintf("t%d_c%d", k, j)) * 20
				chunks[j] = make([]byte, ms*48)
				dur += time.Duration(ms) * time.Millisecond
				pcs[j] = ttsPieceEnd{text: fmt.Sprintf("t%dp%d", k, j), end: dur}
			}
			cumDur += dur
			id := fmt.Sprintf("pipe-done-%d", k+1)
			specs[k] = turnSpec{id: id, dur: dur, endAt: cumDur, pieces: pcs}
			ttK := &ttsCallTurn{
				gen:       uint64(k + 1),
				replyID:   id,
				startedAt: base,
				routed:    true,
				avatar:    true,
				pieces:    pcs,
			}
			turns[k] = ttK
			c3.mu.Lock()
			c3.ttsTurns = append(c3.ttsTurns, ttK)
			for _, ch := range chunks {
				if !c3.avatarPush(ttK.gen, ch, base) {
					c3.mu.Unlock()
					rt.Fatalf("avatarPush gen=%d returned false", ttK.gen)
				}
			}
			c3.mu.Unlock()
		}
		for k := range nTurns {
			c3.onTTSDone(uint64(k+1), false, nil)
		}

		cut3Ms := rapid.IntRange(0, int(cumDur/time.Millisecond)+40).Draw(rt, "cut3Ms")
		cut3 := time.Duration(cut3Ms) * time.Millisecond

		c3.mu.Lock()
		c3.avatarClear(base, true)
		replyOpen3 := c3.replyOpen
		c3.tellHeardLocked(base.Add(cut3))
		c3.mu.Unlock()

		if replyOpen3 {
			rt.Fatalf("replyOpen remained true after completed turns fell back")
		}
		for k, sp := range specs {
			if turns[k].avatar {
				rt.Fatalf("turn %d still marked avatar=true after fallback", k)
			}
			if turns[k].sent != sp.dur {
				rt.Fatalf("turn %d sent=%v, want %v", k, turns[k].sent, sp.dur)
			}
			if !turns[k].playEnd.Equal(base.Add(sp.endAt)) {
				rt.Fatalf("turn %d playEnd=%v, want %v", k, turns[k].playEnd, base.Add(sp.endAt))
			}
		}

		type wantFrame struct{ id, text string }
		var want3 []wantFrame
		var prevEnd time.Duration
		for _, sp := range specs {
			if cut3 < sp.endAt {
				playedK := max(0, min(sp.dur, cut3-prevEnd))
				var parts []string
				for _, p := range sp.pieces {
					if p.end > playedK {
						break
					}
					parts = append(parts, p.text)
				}
				want3 = append(want3, wantFrame{id: sp.id, text: strings.Join(parts, " ")})
			}
			prevEnd = sp.endAt
		}
		got3 := up3.ofType("pipeline.heard")
		if len(got3) != len(want3) {
			rt.Fatalf("cut3=%v cum=%v: got %d frames (%v), want %d (%v)", cut3, cumDur, len(got3), got3, len(want3), want3)
		}
		for i, w := range want3 {
			if got3[i]["id"] != w.id || got3[i]["text"] != w.text {
				rt.Fatalf("frame[%d] = %v, want id=%q text=%q", i, got3[i], w.id, w.text)
			}
		}
		if strings.Contains(buf3.String(), "cut after -") {
			rt.Fatalf("negative played duration logged: %s", buf3.String())
		}

		// Property 4: when c.out can only accept a prefix of held chunks, dropped chunks are excluded from
		// tt.sent, tt.playEnd, c.pace.playEnd, and tellHeardLocked.
		acceptN := rapid.IntRange(0, nChunks).Draw(rt, "acceptChunks")
		c4, up4, _ := heardConversation(t, pipelineWire{})
		c4.version = 2
		c4.av = &avatarStage{}
		// 1 slot for reply{start} plus acceptN audio slots.
		c4.out = make(chan outFrame, 1+acceptN)
		tt4 := &ttsCallTurn{
			gen:       1,
			replyID:   "pipe-drop-prop",
			startedAt: base,
			avatar:    true,
			pieces:    pieces,
		}
		var acceptedDur time.Duration
		for i := range acceptN {
			acceptedDur += time.Duration(chunkMs[i]) * time.Millisecond
		}
		c4.mu.Lock()
		c4.ttsTurns = []*ttsCallTurn{tt4}
		c4.avatarFallBack(base, &avatarTurn{tts: 1, held: held}, "voice instead")
		sent4, playEnd4, paceEnd4 := tt4.sent, tt4.playEnd, c4.pace.playEnd
		c4.tellHeardLocked(base.Add(time.Duration(cutMs) * time.Millisecond))
		c4.mu.Unlock()

		if sent4 != acceptedDur {
			rt.Fatalf("acceptN=%d: tt.sent=%v, want %v", acceptN, sent4, acceptedDur)
		}
		if acceptN == 0 {
			if !playEnd4.IsZero() || !paceEnd4.IsZero() {
				rt.Fatalf("acceptN=0: playEnd=%v paceEnd=%v, want zero", playEnd4, paceEnd4)
			}
		} else if !playEnd4.Equal(paceEnd4) || !playEnd4.Equal(base.Add(acceptedDur)) {
			rt.Fatalf("acceptN=%d: playEnd=%v paceEnd=%v, want %v", acceptN, playEnd4, paceEnd4, base.Add(acceptedDur))
		}
		played4 := min(acceptedDur, time.Duration(cutMs)*time.Millisecond)
		var wantParts4 []string
		for _, p := range pieces {
			if p.end > played4 {
				break
			}
			wantParts4 = append(wantParts4, p.text)
		}
		wantText4 := strings.Join(wantParts4, " ")
		got4 := up4.ofType("pipeline.heard")
		if len(got4) != 1 || got4[0]["text"] != wantText4 {
			rt.Fatalf("acceptN=%d cutMs=%d: pipeline.heard=%v, want text=%q", acceptN, cutMs, got4, wantText4)
		}
	})
}
