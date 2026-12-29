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

// Bounded seeded property: random interleavings of captions, typed input,
// own voice, read-back boundaries, card switches, and AEC toggles never let
// an echoed caption be trusted as owner speech or confirmation. Every run
// starts with an echoed caption followed by AEC on and includes every
// operation type once in random order plus random extras, so the counters
// cannot pass vacuously.
func TestOutboundApprovalEchoTrustProperty(t *testing.T) {
	var (
		echoRuns, toggleOnRuns, toggleOffRuns atomic.Int32
		typedRuns, voiceRuns, cardRuns        atomic.Int32
		readbackRuns, trustedRuns, closeRuns  atomic.Int32
	)
	rapid.Check(t, func(rt *rapid.T) {
		c := newGateConv(true)
		t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
		now := t0
		echoTokens := map[string]bool{}
		lineStarts := map[string]time.Time{}
		trustedHistory := false
		open, openPoisoned := false, false
		openToken := ""
		openStart := time.Time{}
		sawTyped, sawVoice := false, false
		var doneBoundary time.Time

		// Seed: an echo caption captured while echoes is true, then AEC on.
		seedFinal := rapid.Bool().Draw(rt, "seedFinal")
		c.userText("seed-echo", true, seedFinal, now)
		echoTokens["seed-echo"] = true
		lineStarts["seed-echo"] = now
		if !seedFinal {
			open, openPoisoned, openToken, openStart = true, true, "seed-echo", now
		}
		c.updateEchoCancellation(true)
		if c.gate.echoes {
			rt.Fatal("AEC on left echoes true")
		}
		echoRuns.Add(1)

		closeOpen := func() {
			if !open {
				return
			}
			if c.gate.echoes {
				openPoisoned = true
			}
			if openPoisoned {
				echoTokens[openToken] = true
			} else {
				trustedHistory = true
				trustedRuns.Add(1)
			}
			open, openPoisoned = false, false
			openToken = ""
		}

		base := []int{0, 1, 2, 3, 4, 5, 6, 7}
		for i := len(base) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("shuffle-%d", i))
			base[i], base[j] = base[j], base[i]
		}
		ops := append([]int(nil), base...)
		extra := rapid.IntRange(0, 8).Draw(rt, "extra")
		for i := 0; i < extra; i++ {
			ops = append(ops, rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("extra-op-%d", i)))
		}

		for i, op := range ops {
			now = now.Add(time.Second)
			switch op {
			case 0: // caption
				text := fmt.Sprintf("cap-%d", i)
				final := rapid.Bool().Draw(rt, fmt.Sprintf("final-%d", i))
				c.userText(text, true, final, now)
				if open {
					if c.gate.echoes {
						openPoisoned = true
					}
					openToken = text
					lineStarts[text] = openStart
				} else {
					open, openStart, openToken = true, now, text
					openPoisoned = c.gate.echoes
					lineStarts[text] = now
				}
				if openPoisoned {
					echoTokens[text] = true
				}
				if final {
					closeOpen()
				}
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
				typedRuns.Add(1)
				trustedRuns.Add(1)
			case 2: // own voice
				c.own = ownVoice{}
				c.heardOwn(now, true, 6400, false, true)
				if !c.gate.voice.Equal(now) {
					rt.Fatalf("own voice did not open gate.voice at %v", now)
				}
				sawVoice = true
				voiceRuns.Add(1)
			case 3: // AEC on (echoes false)
				before := c.gate.echoes
				c.updateEchoCancellation(true)
				if c.gate.echoes {
					rt.Fatal("AEC on left echoes true")
				}
				if before {
					toggleOnRuns.Add(1)
				}
			case 4: // AEC off (echoes true)
				before := c.gate.echoes
				c.updateEchoCancellation(false)
				if !c.gate.echoes {
					rt.Fatal("AEC off left echoes false")
				}
				if !before {
					toggleOffRuns.Add(1)
				}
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
			}

			line, ok := c.lastUserLineAfter(time.Time{})
			if ok {
				if echoTokens[line] {
					rt.Fatalf("echo caption %q trusted as owner confirmation", line)
				}
				if c.gate.echoes && !sawTyped {
					rt.Fatalf("caption %q trusted while echoes is true", line)
				}
			}
			wantSpoken := sawTyped || sawVoice || (!c.gate.echoes && (trustedHistory || (open && !openPoisoned)))
			if got := c.hasUserSpoken(); got != wantSpoken {
				rt.Fatalf("hasUserSpoken=%v want %v (echoes=%v typed=%v voice=%v trustedHistory=%v open=%v poisoned=%v)",
					got, wantSpoken, c.gate.echoes, sawTyped, sawVoice, trustedHistory, open, openPoisoned)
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
		readbackRuns.Load() == 0 || trustedRuns.Load() == 0 || closeRuns.Load() == 0 {
		t.Fatalf("anti-vacuity: echo=%d on=%d off=%d typed=%d voice=%d card=%d readback=%d trusted=%d close=%d",
			echoRuns.Load(), toggleOnRuns.Load(), toggleOffRuns.Load(), typedRuns.Load(), voiceRuns.Load(),
			cardRuns.Load(), readbackRuns.Load(), trustedRuns.Load(), closeRuns.Load())
	}
}
