package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/telemetry"
)

// PromptSuggestionsEnabled reports whether the process was started with --prompt-suggestions. The flag is fixed at
// construction, so it needs no lock.
func (p *Process) PromptSuggestionsEnabled() bool { return p.promptSuggestions }

// PromptSuggestionPauseEligible reports whether the running process is a headless Claude started with
// --prompt-suggestions whose stdin is still open, so a pause control request can reach it.
func (p *Process) PromptSuggestionPauseEligible() bool {
	return p.start.Agent == "claude" && p.promptSuggestions && p.stdin != nil && p.Alive()
}

// ClaudePromptSuggestionEligible reads the turn state under p.mu and applies the shared native-suggestion predicate.
func (p *Process) ClaudePromptSuggestionEligible() bool {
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

// CodexAssistantSampleEligible reads the process state under p.mu and applies the shared native-suggestion predicate together
// with the connection's unsupported flag and waiting asks.
func (p *Process) CodexAssistantSampleEligible(turnOK bool, threadID, turnID string, unsupported, hasAsks bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return CodexAssistantSampleEligible(
		turnOK, threadID, turnID,
		p.start.Guest, p.start.Visitor, p.start.Round, p.from,
		p.busy, p.compacting, p.model.Supervision, p.model.SupervisionRole,
		p.lastTurnBackground, p.turnError, unsupported, hasAsks,
	)
}

// CodexSampleIdle reports whether no turn is active and no error stands; the sample request may run.
func (p *Process) CodexSampleIdle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.busy && !p.compacting && p.turnError == ""
}

// SampleState reads the latched unsupported state and waiting asks together under c.mu.
func (c *CodexConn) SampleState() (unsupported, hasAsks bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sampleUnsupported, len(c.asks) > 0
}

// HasWaitingAsks reports whether the app-server has questions waiting for an answer.
func (c *CodexConn) HasWaitingAsks() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.asks) > 0
}

// MarkSampleUnsupported latches that thread/sample is unavailable for this connection.
func (c *CodexConn) MarkSampleUnsupported() {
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
