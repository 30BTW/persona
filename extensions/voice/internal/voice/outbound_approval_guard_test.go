package voice

import (
	"context"
	"io"
	"log"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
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
