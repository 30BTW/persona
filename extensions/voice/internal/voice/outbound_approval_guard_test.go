package voice

import (
	"context"
	"fmt"
	"io"
	"log"
	"sync/atomic"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"pgregory.net/rapid"
)

// A non-empty DecisionClass the hub adds in a future version is still a hub
// decision class: the call guardrail must fail closed and keep it on screen.
func TestOutboundApprovalUnknownDecisionClassFailsClosed(t *testing.T) {
	ix := proto.Interaction{
		ID: "ix_future_class", Kind: proto.IxQuestion,
		Questions:     []proto.Question{{Question: "Proceed?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
		DecisionClass: proto.DecisionClass("future_class"),
	}
	if got := classifyCallApproval(ix); got != tierHigh {
		t.Fatalf("unknown DecisionClass %q classified tier %d, want tierHigh", ix.DecisionClass, got)
	}
}

// With echo cancellation off, captions can be the model's own speech coming
// back. They must not count as the owner having spoken or confirming an
// outbound-call approval; typed input and detected own voice still do.
func TestOutboundApprovalEchoCaptionIsNotOwnerSpeech(t *testing.T) {
	now := time.Now()
	c := &conversation{ctx: context.Background(), out: make(chan outFrame, 8), gate: speechGate{echoes: true}}
	c.userText("echoed model speech", true, true, now)
	if c.hasUserSpoken() {
		t.Fatal("an echo caption counted as owner speech")
	}
	if _, ok := c.lastUserLineAfter(now.Add(-time.Second)); ok {
		t.Fatal("an echo caption counted as an owner confirmation line")
	}

	typed := &conversation{ctx: context.Background(), out: make(chan outFrame, 8), gate: speechGate{echoes: true, typed: now}}
	if !typed.hasUserSpoken() {
		t.Fatal("a typed owner line did not count as owner speech")
	}
	voice := &conversation{ctx: context.Background(), out: make(chan outFrame, 8), gate: speechGate{echoes: true, voice: now}}
	if !voice.hasUserSpoken() {
		t.Fatal("detected owner voice did not count as owner speech")
	}
}

// A line the owner typed keeps its typed mark in history, including one held
// while paused and sent when the upstream wakes, so echo mode still trusts it
// as the owner's words after the gate's timestamp is cleared.
func TestTypedLinesStayTrustedWhenEchoes(t *testing.T) {
	now := time.Now()
	c := &conversation{ctx: t.Context(), out: make(chan outFrame, 8), gate: speechGate{echoes: true}}
	c.userTextTyped("confirm", now)
	c.mu.Lock()
	typed := len(c.history) == 1 && c.history[0].typed && c.hasUserSpoken()
	if line, ok := c.lastUserLineAfter(now.Add(-time.Second)); !ok || line != "confirm" {
		c.mu.Unlock()
		t.Fatalf("typed line not trusted as owner confirmation: %q, %v", line, ok)
	}
	c.mu.Unlock()
	if !typed {
		t.Fatal("typed line lost its typed mark in history")
	}

	w := &conversation{
		version: 2, pl: &Plugin{logger: log.New(io.Discard, "", 0)}, ctx: t.Context(), w: liveWire{},
		wake: make(chan struct{}, 1), gate: speechGate{echoes: true},
	}
	w.sus.state = linkWaking
	w.sus.texts = []string{"确认"}
	up := &recLink{left: -1}
	w.up, w.ready = up, true
	w.flushRing()
	if got := up.sent(); len(got) != 1 || got[0] != "确认" {
		t.Fatalf("woken session got %v", got)
	}
	w.mu.Lock()
	w.gate.typed = time.Time{} // prove the trust comes from the history line, not the gate timestamp
	typed = len(w.history) == 1 && w.history[0].typed && w.hasUserSpoken()
	if line, ok := w.lastUserLineAfter(time.Time{}); !ok || line != "确认" {
		w.mu.Unlock()
		t.Fatalf("flushed typed line not trusted as owner confirmation: %q, %v", line, ok)
	}
	w.mu.Unlock()
	if !typed {
		t.Fatal("flushed typed line lost its typed mark in history")
	}
}

func newGateConv(echoes bool) *conversation {
	return &conversation{
		ctx: context.Background(), out: make(chan outFrame, 256),
		p: &Provider{InputRate: 16000}, gate: speechGate{echoes: echoes},
	}
}

// A caption captured while the app records without echo cancellation must
// stay untrusted after AEC is turned back on, in both open and finalized
// lines; an open line touched while echoes is on is poisoned permanently.
func TestEchoCaptionStaysUntrustedAfterAECEnabled(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	since := t0.Add(-time.Second)

	t.Run("finalized echo caption", func(t *testing.T) {
		c := newGateConv(true)
		c.userText("echo-confirm", true, true, t0)
		c.updateEchoCancellation(true)
		if c.gate.echoes {
			t.Fatal("AEC on did not clear echoes")
		}
		if c.hasUserSpoken() {
			t.Fatal("old echo caption counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("old echo caption counted as confirmation after AEC on: %q", line)
		}
	})

	t.Run("open echo caption finalized after AEC on", func(t *testing.T) {
		c := newGateConv(true)
		c.userText("echo", true, false, t0)
		c.updateEchoCancellation(true)
		c.userText("echo-confirm", true, true, t0)
		if c.hasUserSpoken() {
			t.Fatal("open echo caption counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("open echo caption counted as confirmation after AEC on: %q", line)
		}
	})

	t.Run("open caption poisoned while AEC off", func(t *testing.T) {
		c := newGateConv(false)
		c.userText("confirm", true, false, t0)
		c.updateEchoCancellation(false) // AEC off: echoes true
		c.userText("confirm", true, true, t0)
		c.updateEchoCancellation(true) // AEC on again: must not wash the echoed line
		if c.hasUserSpoken() {
			t.Fatal("caption updated while AEC off was trusted after AEC on")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("caption updated while AEC off counted as confirmation after AEC on: %q", line)
		}
	})

	t.Run("closeUser while AEC off poisons open caption", func(t *testing.T) {
		c := newGateConv(false)
		c.userText("confirm", true, false, t0)
		c.updateEchoCancellation(false)
		c.closeUser()
		c.updateEchoCancellation(true)
		if c.hasUserSpoken() {
			t.Fatal("caption closed while AEC off counted as owner speech")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("caption closed while AEC off counted as confirmation: %q", line)
		}
	})

	t.Run("normal AEC caption typed and voice stay trusted", func(t *testing.T) {
		normal := newGateConv(false)
		normal.userText("confirm", true, true, t0)
		if !normal.hasUserSpoken() {
			t.Fatal("normal AEC caption did not count as owner speech")
		}
		if line, ok := normal.lastUserLineAfter(since); !ok || line != "confirm" {
			t.Fatalf("normal AEC caption not trusted: %q, %v", line, ok)
		}
		typed := newGateConv(true)
		typed.updateEchoCancellation(false)
		typed.userTextTyped("confirm", t0)
		if !typed.hasUserSpoken() {
			t.Fatal("typed line did not count while AEC off")
		}
		if line, ok := typed.lastUserLineAfter(since); !ok || line != "confirm" {
			t.Fatalf("typed line not trusted while AEC off: %q, %v", line, ok)
		}
		voice := newGateConv(true)
		voice.gate.voice = t0
		if !voice.hasUserSpoken() {
			t.Fatal("detected owner voice did not count while AEC off")
		}
	})
}

// A caption that arrives after AEC is turned on for speech recorded while
// the app had no echo cancellation (old speech timestamp, or no explicit
// speech timestamp within captionLateMost) stays untrusted; speech after the
// boundary and captions after the isolation window stay trusted.
func TestDelayedEchoCaptionAfterAECOnStaysUntrusted(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var fakeNow time.Time
	setVar(t, &clock, func() time.Time { return fakeNow })
	since := t0.Add(-time.Minute)

	t.Run("delayed caption with old spoke timestamp", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(11 * time.Second)
		c.userText("echo-confirm", true, true, t0.Add(9*time.Second))
		if c.hasUserSpoken() {
			t.Fatal("delayed caption with old spoke counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("delayed caption with old spoke counted as confirmation after AEC on: %q", line)
		}
	})

	t.Run("delayed caption without spoke inside captionLateMost", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(12 * time.Second)
		c.userText("confirm", true, true, time.Time{})
		if c.hasUserSpoken() {
			t.Fatal("delayed caption without spoke counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("delayed caption without spoke counted as confirmation after AEC on: %q", line)
		}
	})

	t.Run("delayed caption with arrival time as spoke inside captionLateMost", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(12 * time.Second)
		c.userText("confirm", true, true, fakeNow)
		if c.hasUserSpoken() {
			t.Fatal("arrival-time caption counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("arrival-time caption counted as confirmation after AEC on: %q", line)
		}
	})

	t.Run("delayed open caption finalized after AEC on", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(11 * time.Second)
		c.userText("echo", true, false, t0.Add(9*time.Second))
		fakeNow = t0.Add(12 * time.Second)
		c.userText("echo-confirm", true, true, t0.Add(9*time.Second))
		if c.hasUserSpoken() {
			t.Fatal("delayed open caption counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("delayed open caption counted as confirmation after AEC on: %q", line)
		}
	})

	t.Run("new speech after AEC on stays trusted", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(12 * time.Second)
		c.userText("confirm", true, true, t0.Add(11*time.Second))
		if !c.hasUserSpoken() {
			t.Fatal("new speech after AEC on did not count as owner speech")
		}
		if line, ok := c.lastUserLineAfter(t0.Add(10 * time.Second)); !ok || line != "confirm" {
			t.Fatalf("new speech after AEC on not trusted: %q, %v", line, ok)
		}
	})

	t.Run("first untimestamped caption between captionLateMost and captionHeldMost stays echoed", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(10*time.Second + captionLateMost + time.Second)
		c.userText("confirm", true, true, time.Time{})
		if c.hasUserSpoken() {
			t.Fatal("first untimestamped caption inside captionHeldMost counted as owner speech")
		}
		if line, ok := c.lastUserLineAfter(since); ok {
			t.Fatalf("first untimestamped caption inside captionHeldMost counted as confirmation: %q", line)
		}
	})

	t.Run("first untimestamped caption after captionHeldMost stays trusted", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(10*time.Second + captionHeldMost + time.Second)
		c.userText("confirm", true, true, time.Time{})
		if !c.hasUserSpoken() {
			t.Fatal("first caption after captionHeldMost did not count as owner speech")
		}
		if line, ok := c.lastUserLineAfter(t0.Add(10 * time.Second)); !ok || line != "confirm" {
			t.Fatalf("first caption after captionHeldMost not trusted: %q, %v", line, ok)
		}
	})

	t.Run("new speech inside captionHeldMost stays trusted", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(10*time.Second + captionLateMost + time.Second)
		c.userText("confirm", true, true, t0.Add(10*time.Second+3500*time.Millisecond))
		if !c.hasUserSpoken() {
			t.Fatal("new speech after AEC on inside captionHeldMost did not count as owner speech")
		}
		if line, ok := c.lastUserLineAfter(t0.Add(10 * time.Second)); !ok || line != "confirm" {
			t.Fatalf("new speech after AEC on inside captionHeldMost not trusted: %q, %v", line, ok)
		}
	})

	t.Run("trusted user line before late caption uses captionLateMost", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		c.updateEchoCancellation(true)
		fakeNow = t0.Add(11 * time.Second)
		c.userTextTyped("typed", fakeNow)
		c.gate.user, c.gate.typed = fakeNow, fakeNow
		fakeNow = t0.Add(10*time.Second + captionLateMost + time.Second)
		c.userText("confirm", true, true, time.Time{})
		if !c.hasUserSpoken() {
			t.Fatal("late caption after a trusted user line did not count as owner speech")
		}
		if line, ok := c.lastUserLineAfter(t0.Add(10 * time.Second)); !ok || line != "confirm" {
			t.Fatalf("late caption after a trusted user line not trusted: %q, %v", line, ok)
		}
	})

	t.Run("typed line and own voice stay trusted after AEC on", func(t *testing.T) {
		fakeNow = t0
		typed := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		typed.updateEchoCancellation(true)
		fakeNow = t0.Add(11 * time.Second)
		typed.userTextTyped("confirm", fakeNow)
		if !typed.hasUserSpoken() {
			t.Fatal("typed line did not count after AEC on")
		}
		if line, ok := typed.lastUserLineAfter(t0.Add(10 * time.Second)); !ok || line != "confirm" {
			t.Fatalf("typed line not trusted after AEC on: %q, %v", line, ok)
		}
		voice := newGateConv(true)
		fakeNow = t0.Add(10 * time.Second)
		voice.updateEchoCancellation(true)
		fakeNow = t0.Add(11 * time.Second)
		voice.gate.voice = fakeNow
		if !voice.hasUserSpoken() {
			t.Fatal("own voice did not count after AEC on")
		}
	})
}

// Bounded seeded property: random interleavings of captions, typed input,
// own voice, read-back boundaries, card switches, AEC toggles, delayed
// no-AEC captions injected after AEC is turned on, and first untimestamped
// captions inside and after the captionHeldMost window never let an echoed
// caption be trusted as owner speech or confirmation. Every run starts with
// an echoed caption followed by AEC on and includes every operation type once
// in random order plus random extras, so the counters cannot pass vacuously.
func TestOutboundApprovalEchoTrustProperty(t *testing.T) {
	var (
		echoRuns, toggleOnRuns, toggleOffRuns atomic.Int32
		typedRuns, voiceRuns, cardRuns        atomic.Int32
		readbackRuns, trustedRuns, closeRuns  atomic.Int32
		delayedEchoRuns, heldEchoRuns         atomic.Int32
		heldTrustedRuns, poisonedDeltaRuns    atomic.Int32
	)
	var fakeNow time.Time
	setVar(t, &clock, func() time.Time { return fakeNow })
	rapid.Check(t, func(rt *rapid.T) {
		c := newGateConv(true)
		t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
		now := t0
		fakeNow = now
		echoTokens := map[string]bool{}
		lineStarts := map[string]time.Time{}
		trustedHistory := false
		open, openPoisoned := false, false
		openToken := ""
		openStart := time.Time{}
		sawTyped, sawVoice := false, false
		echoes := true
		var echoesEndedAt, lastTrustedAt, lastVoiceAt time.Time
		var doneBoundary time.Time

		firstCaption := func() bool {
			if open {
				return false
			}
			if echoesEndedAt.IsZero() {
				return true
			}
			return !lastTrustedAt.After(echoesEndedAt) && !lastVoiceAt.After(echoesEndedAt)
		}
		oracleEchoed := func(startedAt, spoke time.Time) bool {
			if echoes {
				return true
			}
			if echoesEndedAt.IsZero() {
				return false
			}
			if !startedAt.IsZero() && !startedAt.After(echoesEndedAt) {
				return true
			}
			if !spoke.IsZero() && !spoke.After(echoesEndedAt) {
				return true
			}
			arrivalOnly := (spoke.IsZero() || spoke.Equal(now)) && (startedAt.IsZero() || startedAt.Equal(now))
			if !arrivalOnly {
				return false
			}
			window := captionLateMost
			if firstCaption() {
				window = captionHeldMost
			}
			return !now.After(echoesEndedAt.Add(window))
		}

		closeOpen := func() {
			if !open {
				return
			}
			if echoes {
				openPoisoned = true
			}
			if openPoisoned {
				echoTokens[openToken] = true
			} else {
				trustedHistory = true
				trustedRuns.Add(1)
				if openStart.After(lastTrustedAt) {
					lastTrustedAt = openStart
				}
			}
			open, openPoisoned = false, false
			openToken = ""
		}

		applyCaption := func(text string, final bool, spoke time.Time) {
			startedAt := spoke
			if startedAt.IsZero() {
				startedAt = now
			}
			c.userText(text, true, final, spoke)
			if open {
				openToken = text
				lineStarts[text] = openStart
				if oracleEchoed(openStart, spoke) {
					openPoisoned = true
				}
			} else {
				openPoisoned = oracleEchoed(startedAt, spoke)
				open, openStart, openToken = true, startedAt, text
				lineStarts[text] = startedAt
			}
			if openPoisoned {
				echoTokens[text] = true
			}
			if final {
				closeOpen()
			}
		}

		// Seed: an echo caption captured while echoes is true, then AEC on.
		seedFinal := rapid.Bool().Draw(rt, "seedFinal")
		applyCaption("seed-echo", seedFinal, now)
		echoTokens["seed-echo"] = true
		fakeNow = now
		c.updateEchoCancellation(true)
		echoes = false
		echoesEndedAt = now
		if c.gate.echoes {
			rt.Fatal("AEC on left echoes true")
		}
		echoRuns.Add(1)

		base := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
		for i := len(base) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("shuffle-%d", i))
			base[i], base[j] = base[j], base[i]
		}
		ops := append([]int(nil), base...)
		extra := rapid.IntRange(0, 8).Draw(rt, "extra")
		for i := 0; i < extra; i++ {
			ops = append(ops, rapid.IntRange(0, 11).Draw(rt, fmt.Sprintf("extra-op-%d", i)))
		}

		for i, op := range ops {
			now = now.Add(time.Second)
			fakeNow = now
			switch op {
			case 0: // caption
				text := fmt.Sprintf("cap-%d", i)
				final := rapid.Bool().Draw(rt, fmt.Sprintf("final-%d", i))
				explicit := rapid.Bool().Draw(rt, fmt.Sprintf("explicit-%d", i))
				var spoke time.Time
				if explicit {
					spoke = now.Add(-500 * time.Millisecond)
				}
				applyCaption(text, final, spoke)
			case 1: // typed input
				if open {
					c.closeUser()
					closeOpen()
				}
				text := fmt.Sprintf("typed-%d", i)
				c.userTextTyped(text, now)
				c.gate.user, c.gate.typed = now, now
				lineStarts[text] = now
				trustedHistory = true
				sawTyped = true
				if now.After(lastTrustedAt) {
					lastTrustedAt = now
				}
				typedRuns.Add(1)
				trustedRuns.Add(1)
			case 2: // own voice
				c.own = ownVoice{}
				c.heardOwn(now, true, 6400, false, true)
				if !c.gate.voice.Equal(now) {
					rt.Fatalf("own voice did not open gate.voice at %v", now)
				}
				sawVoice = true
				lastVoiceAt = now
				voiceRuns.Add(1)
			case 3: // AEC on (echoes false)
				before := c.gate.echoes
				c.updateEchoCancellation(true)
				if c.gate.echoes {
					rt.Fatal("AEC on left echoes true")
				}
				if before {
					echoesEndedAt = now
					toggleOnRuns.Add(1)
				}
				echoes = false
			case 4: // AEC off (echoes true)
				before := c.gate.echoes
				c.updateEchoCancellation(false)
				if !c.gate.echoes {
					rt.Fatal("AEC off left echoes false")
				}
				if !before {
					echoesEndedAt = time.Time{}
					toggleOffRuns.Add(1)
				}
				echoes = true
				if open {
					openPoisoned = true
					echoTokens[openToken] = true
				}
			case 5: // readback reply-end boundary
				card := fmt.Sprintf("card-rb-%d", i)
				c.startAsk(card)
				c.mu.Lock()
				c.askTold = true
				c.askConfirmCard = card
				c.askReadbackSentAt = now.Add(-time.Second)
				c.askReadbackReplied = true
				c.askReadbackDoneAt = time.Time{}
				c.noteReadbackReplyEndLocked(now)
				c.mu.Unlock()
				doneBoundary = now
				if line, ok := c.lastUserLineAfter(now); ok {
					rt.Fatalf("line starting at or before reply-end counted: %q", line)
				}
				readbackRuns.Add(1)
			case 6: // card switch
				c.startAsk(fmt.Sprintf("card-%d", i%2))
				c.mu.Lock()
				cleared := c.askConfirmCard == "" && c.askReadbackDoneAt.IsZero() && !c.askReadbackReplied
				c.mu.Unlock()
				if !cleared {
					rt.Fatal("card switch did not clear confirmation binding")
				}
				cardRuns.Add(1)
			case 7: // closeUser
				if open {
					c.closeUser()
					closeOpen()
					closeRuns.Add(1)
				}
			case 8: // delayed no-AEC caption injected right after AEC on
				c.updateEchoCancellation(false)
				echoes = true
				echoesEndedAt = time.Time{}
				if open {
					openPoisoned = true
					echoTokens[openToken] = true
				}
				fakeNow = now
				c.updateEchoCancellation(true)
				echoes = false
				echoesEndedAt = now
				if c.gate.echoes {
					rt.Fatal("AEC on left echoes true")
				}
				now = now.Add(500 * time.Millisecond)
				fakeNow = now
				text := fmt.Sprintf("delayed-%d", i)
				var spoke time.Time
				if rapid.Bool().Draw(rt, fmt.Sprintf("delayed-old-%d", i)) {
					spoke = now.Add(-time.Second)
				}
				if !oracleEchoed(spoke, spoke) {
					rt.Fatal("delayed no-AEC caption oracle did not mark echoed")
				}
				applyCaption(text, true, spoke)
				if !echoTokens[text] {
					rt.Fatalf("delayed caption %q was not marked echoed", text)
				}
				delayedEchoRuns.Add(1)
			case 11: // later delta on an echoed open line
				if open {
					c.closeUser()
					closeOpen()
				}
				c.updateEchoCancellation(false)
				echoes = true
				echoesEndedAt = time.Time{}
				fakeNow = now
				c.updateEchoCancellation(true)
				echoes = false
				echoesEndedAt = now
				if c.gate.echoes {
					rt.Fatal("AEC on left echoes true")
				}
				now = now.Add(500 * time.Millisecond)
				fakeNow = now
				text := fmt.Sprintf("open-echo-%d", i)
				applyCaption(text, false, time.Time{})
				if !echoTokens[text] {
					rt.Fatalf("open delayed caption %q was not marked echoed", text)
				}
				now = now.Add(500 * time.Millisecond)
				fakeNow = now
				if !c.captionLineEchoed(now, now) {
					rt.Fatalf("later delta on echoed open line %q was not echoed", text)
				}
				next := fmt.Sprintf("open-echo-delta-%d", i)
				applyCaption(next, true, now)
				if !echoTokens[next] {
					rt.Fatalf("final delta on echoed open line %q was not marked echoed", next)
				}
				poisonedDeltaRuns.Add(1)
			case 9, 10: // first untimestamped caption inside / after captionHeldMost
				if open {
					c.closeUser()
					closeOpen()
				}
				c.updateEchoCancellation(false)
				echoes = true
				echoesEndedAt = time.Time{}
				fakeNow = now
				c.updateEchoCancellation(true)
				echoes = false
				echoesEndedAt = now
				if c.gate.echoes {
					rt.Fatal("AEC on left echoes true")
				}
				delay, wantEchoed := captionLateMost+time.Second, true
				if op == 10 {
					delay, wantEchoed = captionHeldMost+time.Second, false
				}
				now = now.Add(delay)
				fakeNow = now
				if !firstCaption() {
					rt.Fatal("first untimestamped caption oracle saw a prior trusted turn")
				}
				text := fmt.Sprintf("first-%d", i)
				if got := oracleEchoed(now, time.Time{}); got != wantEchoed {
					rt.Fatalf("oracle echoed=%v want %v", got, wantEchoed)
				}
				applyCaption(text, true, time.Time{})
				if echoTokens[text] != wantEchoed {
					rt.Fatalf("first untimestamped caption %q echoed=%v want %v", text, echoTokens[text], wantEchoed)
				}
				if wantEchoed {
					heldEchoRuns.Add(1)
				} else {
					heldTrustedRuns.Add(1)
				}
			}

			if c.gate.echoes != echoes {
				rt.Fatalf("gate.echoes=%v want %v", c.gate.echoes, echoes)
			}
			line, ok := c.lastUserLineAfter(time.Time{})
			if ok {
				if echoTokens[line] {
					rt.Fatalf("echo caption %q trusted as owner confirmation", line)
				}
				if echoes && !sawTyped {
					rt.Fatalf("caption %q trusted while echoes is true", line)
				}
			}
			wantSpoken := sawTyped || sawVoice || (!echoes && (trustedHistory || (open && !openPoisoned)))
			if got := c.hasUserSpoken(); got != wantSpoken {
				rt.Fatalf("hasUserSpoken=%v want %v (echoes=%v typed=%v voice=%v trustedHistory=%v open=%v poisoned=%v)",
					got, wantSpoken, echoes, sawTyped, sawVoice, trustedHistory, open, openPoisoned)
			}
			if !doneBoundary.IsZero() {
				if l, ok := c.lastUserLineAfter(doneBoundary); ok {
					if echoTokens[l] {
						rt.Fatalf("echo caption %q trusted after reply-end", l)
					}
					if !lineStarts[l].After(doneBoundary) {
						rt.Fatalf("line %q started at %v, not after reply-end %v", l, lineStarts[l], doneBoundary)
					}
				}
			}
		}
	})
	if echoRuns.Load() == 0 || toggleOnRuns.Load() == 0 || toggleOffRuns.Load() == 0 ||
		typedRuns.Load() == 0 || voiceRuns.Load() == 0 || cardRuns.Load() == 0 ||
		readbackRuns.Load() == 0 || trustedRuns.Load() == 0 || closeRuns.Load() == 0 ||
		delayedEchoRuns.Load() == 0 || heldEchoRuns.Load() == 0 || heldTrustedRuns.Load() == 0 ||
		poisonedDeltaRuns.Load() == 0 {
		t.Fatalf("anti-vacuity: echo=%d on=%d off=%d typed=%d voice=%d card=%d readback=%d trusted=%d close=%d delayed=%d heldEcho=%d heldTrusted=%d poisonedDelta=%d",
			echoRuns.Load(), toggleOnRuns.Load(), toggleOffRuns.Load(), typedRuns.Load(), voiceRuns.Load(),
			cardRuns.Load(), readbackRuns.Load(), trustedRuns.Load(), closeRuns.Load(), delayedEchoRuns.Load(),
			heldEchoRuns.Load(), heldTrustedRuns.Load(), poisonedDeltaRuns.Load())
	}
}

// A realistic monotonic clock that advances 1 microsecond per call catches
// duplicate clock() calls between event handling and userText: a delayed
// no-AEC caption arriving through handleLocked or handleDictation after AEC
// is turned on must stay echoed and must not update gate.user, open the
// speech gate, or trigger lateWords.
func TestDelayedEchoCaptionThroughEventPathWithMonotonicClock(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var fakeNow time.Time
	setVar(t, &clock, func() time.Time {
		fakeNow = fakeNow.Add(time.Microsecond)
		return fakeNow
	})
	lateTracker := func(c *conversation, after time.Time) *tracker {
		return &tracker{
			c: c, ops: make(chan func(), 8), refused: map[string]*voiceRun{},
			late: lateRun{id: "run-late", after: after, until: after.Add(time.Minute)},
		}
	}

	t.Run("handleLocked evUser delayed caption", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		c.updateEchoCancellation(true)
		ended := fakeNow
		fakeNow = ended.Add(time.Second)
		tr := lateTracker(c, t0)
		c.runs = tr
		c.mu.Lock()
		c.handleLocked(0, event{kind: evUser, text: "confirm", replace: true, final: true})
		c.mu.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.history) != 1 || !c.history[0].echoed {
			t.Fatalf("delayed evUser caption was not marked echoed: history=%+v", c.history)
		}
		if c.hasUserSpoken() {
			t.Fatal("delayed evUser caption counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(t0); ok {
			t.Fatalf("delayed evUser caption counted as confirmation after AEC on: %q", line)
		}
		if !c.gate.user.IsZero() || c.gate.openSince(ended, fakeNow) {
			t.Fatalf("delayed evUser caption polluted gate.user: %v (openSince=%v)", c.gate.user, c.gate.openSince(ended, fakeNow))
		}
		tr.lateMu.Lock()
		defer tr.lateMu.Unlock()
		if tr.late.id != "run-late" {
			t.Fatalf("delayed echo caption triggered lateWords: late=%+v", tr.late)
		}
	})

	t.Run("handleDictation evUser delayed caption", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		c.dictation = true
		c.updateEchoCancellation(true)
		ended := fakeNow
		fakeNow = ended.Add(time.Second)
		c.mu.Lock()
		c.handleLocked(0, event{kind: evUser, id: "u1", text: "confirm", replace: true, final: true})
		c.mu.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.history) != 1 || !c.history[0].echoed {
			t.Fatalf("delayed dictation caption was not marked echoed: history=%+v", c.history)
		}
		if c.hasUserSpoken() {
			t.Fatal("delayed dictation caption counted as owner speech after AEC on")
		}
		if line, ok := c.lastUserLineAfter(t0); ok {
			t.Fatalf("delayed dictation caption counted as confirmation after AEC on: %q", line)
		}
		if !c.gate.user.IsZero() || c.gate.openSince(ended, fakeNow) {
			t.Fatalf("delayed dictation caption polluted gate.user: %v", c.gate.user)
		}
	})

	t.Run("old spoke delayed caption does not pollute gate or lateWords", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		c.updateEchoCancellation(true)
		ended := fakeNow
		fakeNow = ended.Add(1500 * time.Millisecond)
		c.pace.voice = ended.Add(-500 * time.Millisecond)
		tr := lateTracker(c, t0)
		c.runs = tr
		c.mu.Lock()
		c.handleLocked(0, event{kind: evUser, text: "confirm", replace: true, final: true})
		c.mu.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.history) != 1 || !c.history[0].echoed {
			t.Fatalf("old-spoke delayed caption was not marked echoed: history=%+v", c.history)
		}
		if !c.gate.user.IsZero() || c.gate.openSince(ended, fakeNow) {
			t.Fatalf("old-spoke delayed caption polluted gate.user: %v", c.gate.user)
		}
		tr.lateMu.Lock()
		defer tr.lateMu.Unlock()
		if tr.late.id != "run-late" {
			t.Fatalf("old-spoke delayed echo caption triggered lateWords: late=%+v", tr.late)
		}
	})

	t.Run("poisoned open line later delta does not pollute gate or lateWords", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		c.updateEchoCancellation(true)
		ended := fakeNow
		fakeNow = ended.Add(time.Second)
		c.mu.Lock()
		c.handleLocked(0, event{kind: evUser, text: "echo", replace: true, final: false})
		openEchoed := c.user != nil && c.user.echoed
		c.mu.Unlock()
		if !openEchoed {
			t.Fatal("first delayed non-final frame did not open an echoed line")
		}
		fakeNow = ended.Add(2 * time.Second)
		tr := lateTracker(c, t0)
		c.mu.Lock()
		c.runs = tr
		c.handleLocked(0, event{kind: evUser, text: "echo-confirm", replace: true, final: true})
		c.mu.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.history) != 1 || !c.history[0].echoed {
			t.Fatalf("final frame of echoed line was not marked echoed: history=%+v", c.history)
		}
		if !c.gate.user.IsZero() || c.gate.openSince(ended, fakeNow) {
			t.Fatalf("later delta of echoed line polluted gate.user: %v", c.gate.user)
		}
		tr.lateMu.Lock()
		defer tr.lateMu.Unlock()
		if tr.late.id != "run-late" {
			t.Fatalf("later delta of echoed line triggered lateWords: late=%+v", tr.late)
		}
	})

	t.Run("new speech after AEC on still updates gate and triggers lateWords", func(t *testing.T) {
		fakeNow = t0
		c := newGateConv(true)
		c.updateEchoCancellation(true)
		ended := fakeNow
		fakeNow = ended.Add(2 * time.Second)
		c.pace.voice = ended.Add(500 * time.Millisecond)
		c.pace.voiceStart = ended.Add(400 * time.Millisecond)
		tr := lateTracker(c, t0)
		c.runs = tr
		c.mu.Lock()
		c.handleLocked(0, event{kind: evUser, text: "confirm", replace: true, final: true})
		c.mu.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.history) != 1 || c.history[0].echoed {
			t.Fatalf("new speech after AEC on was marked echoed: history=%+v", c.history)
		}
		if !c.hasUserSpoken() {
			t.Fatal("new speech after AEC on did not count as owner speech")
		}
		if c.gate.user.IsZero() || !c.gate.openSince(ended, fakeNow) {
			t.Fatalf("new speech after AEC on did not update gate.user: %v", c.gate.user)
		}
		tr.lateMu.Lock()
		defer tr.lateMu.Unlock()
		if tr.late.id == "run-late" {
			t.Fatal("trusted new speech caption did not trigger lateWords")
		}
	})
}
