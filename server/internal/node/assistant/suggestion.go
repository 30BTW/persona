package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/telemetry"
)

// PauseSuggestions has every running headless Claude that was started with --prompt-suggestions, and still takes
// requests, stop or go on printing them. The Node's mutex is not held.
func (o *Owner) PauseSuggestions(paused bool) {
	for _, p := range o.Active() {
		if p.start.Agent != "claude" || !p.promptSuggestions || p.stdin == nil || !p.Alive() {
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = p.Control(ctx, map[string]any{"subtype": "set_prompt_suggestions_paused", "paused": paused})
		}()
	}
}

// AwaitSuggestion has b wait for what p suggests after the turn that just ended, if p does.
func (p *Process) AwaitSuggestion(b *NativeSuggestionBook, h NativeSuggestionHost) {
	if p.promptSuggestions && p.suggests() {
		b.ArmClaudeWait(p.ID(), 0, h)
	}
}

// Suggested has b keep what p suggested, unless p's turn is not one to suggest after.
func (p *Process) Suggested(b *NativeSuggestionBook, raw string, h NativeSuggestionHost) {
	if p.suggests() {
		b.Set(p.ID(), raw, h)
	}
}

// SampleNext has b ask c's app-server what the owner may say next, once turn of thread completed and nothing waits.
func (c *CodexConn) SampleNext(b *NativeSuggestionBook, thread, turn string, completed bool, h NativeSuggestionHost) {
	c.mu.Lock()
	unsupported, hasAsks := c.sampleUnsupported, len(c.asks) > 0
	c.mu.Unlock()
	if c.p.sampleEligible(completed, thread, turn, unsupported, hasAsks) {
		b.StartCodexSample(c.p.ID(), c, thread, turn, c.markSampleUnsupported, c.p.sampleIdle, h)
	}
}

// suggests reads the turn state under p.mu and applies the shared native-suggestion predicate.
func (p *Process) suggests() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return ClaudePromptSuggestionEligible(
		p.start.Guest, p.start.Visitor, p.start.Round, p.from,
		p.busy, p.compacting, p.model.Supervision, p.model.SupervisionRole,
		p.lastTurnBackground, p.turnError, p.interruptedAt,
	)
}

// SetTurnBackgroundFromInput records background state from the delivery mark and the input text itself.
func (p *Process) SetTurnBackgroundFromInput(text string, supervision bool) {
	background := supervision || IsBackgroundInputText(text)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastTurnBackground = background
}

// sampleEligible reads the process state under p.mu and applies the shared native-suggestion predicate together
// with the connection's unsupported flag and waiting asks.
func (p *Process) sampleEligible(turnOK bool, threadID, turnID string, unsupported, hasAsks bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return CodexAssistantSampleEligible(
		turnOK, threadID, turnID,
		p.start.Guest, p.start.Visitor, p.start.Round, p.from,
		p.busy, p.compacting, p.model.Supervision, p.model.SupervisionRole,
		p.lastTurnBackground, p.turnError, unsupported, hasAsks,
	)
}

// sampleIdle reports whether no turn is active and no error stands; the sample request may run.
func (p *Process) sampleIdle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.busy && !p.compacting && p.turnError == ""
}

// HasWaitingAsks reports whether the app-server has questions waiting for an answer.
func (c *CodexConn) HasWaitingAsks() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.asks) > 0
}

// markSampleUnsupported latches that thread/sample is unavailable for this connection.
func (c *CodexConn) markSampleUnsupported() {
	c.mu.Lock()
	c.sampleUnsupported = true
	c.mu.Unlock()
}

// CallWithID sends a JSON-RPC request and invokes onID(id) just before the frame is written, so the caller can cancel it
// with thread/sample/cancel. The connection's own pending table is used; the caller holds no connection lock.
func (c *CodexConn) CallWithID(ctx context.Context, method string, params, out any, onID func(int64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("codex app-server exited")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan codexReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if onID != nil {
		onID(id)
	}
	if err := c.Send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	if method == "turn/start" {
		telemetry.NodeSendOf(ctx).Mark("codex_turn_sent", true)
	}
	ended := c.ended
	if ended == nil && c.p != nil {
		ended = c.p.Exited()
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return r.err
		}
		if out != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, out)
		}
		return nil
	case <-ended:
		return errors.New("codex app-server exited")
	case <-ctx.Done():
		return ctx.Err()
	}
}
