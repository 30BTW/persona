package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

var suggestReads = []time.Duration{0, 2 * time.Second, 5 * time.Second, 10 * time.Second}

func (n *Node) SuggestionEligible(id string) bool {
	n.mu.Lock()
	watched := n.watches[id] != nil || n.waiting[id] != nil
	n.mu.Unlock()
	return watched && !n.hasPendingInteraction(id) && !n.activeAskTable().Active(id)
}

func (n *Node) NotifySuggestionsChanged() { n.notifySessionsSoon() }

func (n *Node) PauseClaudePromptSuggestions(paused bool) {
	n.mu.Lock()
	var sends []func(context.Context, map[string]any) error
	for _, p := range n.processes.Active() {
		if p.promptSuggestions && p.stdin != nil && p.alive() {
			sends = append(sends, p.control)
		}
	}
	n.mu.Unlock()
	nodeassistant.PauseClaudePromptSuggestions(paused, sends)
}

func (n *Node) LogSuggestion(format string, args ...any) { n.logf(format, args...) }

func (n *Node) noteStatus(id, agent, pane, status string) string {
	var poke func()
	if n.events != nil {
		poke = func() { n.events.Poke(false) }
	}
	return n.suggests.NoteTerminalStatus(id, agent, pane, status, suggestReads, func(ctx context.Context, p string) (string, error) {
		return n.readPaneANSI(ctx, p, "visible", 60)
	}, poke)
}

func (n *Node) claudePromptSuggestionsWanted(ctx context.Context, launcher, origin string, isolated, router, spare, tui bool, round spawnRound, exec modelExecution) bool {
	v := n.claudeV.cached()
	if v == "" && ctx != nil {
		v = n.claudeV.get(ctx)
	}
	return nodeassistant.ClaudePromptSuggestionsWanted(n.suggests.Enabled(), launcher, origin, isolated, router, spare, tui, round.anchor != "", exec.SupervisionRole, exec.Source.Routine, v)
}

func (n *Node) armClaudePromptSuggestionWait(p *assistantProc) {
	if p == nil || !p.promptSuggestions {
		return
	}
	p.mu.Lock()
	ok := nodeassistant.ClaudePromptSuggestionEligible(p.guest, p.visitor, p.round, p.origin, p.busy, p.compacting, p.model.supervision, p.model.SupervisionRole, p.lastTurnBackground, p.turnError, p.interruptedAt)
	p.mu.Unlock()
	if ok {
		n.suggests.ArmClaudeWait(p.id, 0, n)
	}
}

func (n *Node) recordClaudePromptSuggestion(p *assistantProc, raw string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	ok := nodeassistant.ClaudePromptSuggestionEligible(p.guest, p.visitor, p.round, p.origin, p.busy, p.compacting, p.model.supervision, p.model.SupervisionRole, p.lastTurnBackground, p.turnError, p.interruptedAt)
	p.mu.Unlock()
	if ok {
		n.suggests.Set(p.id, raw, n)
	}
}

func (n *Node) maybeSampleCodexAssistant(p *assistantProc, c *codexConn, threadID, turnID string, turnOK bool) {
	if p == nil || c == nil {
		return
	}
	p.mu.Lock()
	busy, compacting, sup, role, bg, terr := p.busy, p.compacting, p.model.supervision, p.model.SupervisionRole, p.lastTurnBackground, p.turnError
	p.mu.Unlock()
	c.mu.Lock()
	unsupported, hasAsks := c.sampleUnsupported, len(c.asks) > 0
	c.mu.Unlock()
	if !nodeassistant.CodexAssistantSampleEligible(turnOK, threadID, turnID, p.guest, p.visitor, p.round, p.origin, busy, compacting, sup, role, bg, terr, unsupported, hasAsks) {
		return
	}
	n.suggests.StartCodexSample(p.id, c, threadID, turnID,
		func() { c.mu.Lock(); c.sampleUnsupported = true; c.mu.Unlock() },
		func() bool { p.mu.Lock(); defer p.mu.Unlock(); return !p.busy && !p.compacting && p.turnError == "" }, n)
}

func (c *codexRemote) maybeSampleThread(t remoteThread, turnID string, turnOK bool) {
	if !turnOK || t.id == "" || t.publicID == "" || turnID == "" || t.parent != "" || t.archived || t.provisional || !t.joined || t.plan != nil {
		return
	}
	c.mu.Lock()
	wire, unsupported, hasAsk := c.wire, c.sampleUnsupported, false
	for _, a := range c.asks {
		if a.thread == t.id {
			hasAsk = true
			break
		}
	}
	c.mu.Unlock()
	if wire == nil || unsupported || hasAsk {
		return
	}
	c.n.suggests.StartCodexSample(t.publicID, wire, t.id, turnID,
		func() { c.mu.Lock(); c.sampleUnsupported = true; c.mu.Unlock() },
		func() bool {
			c.mu.Lock()
			cur, ok := c.threads[t.id]
			c.mu.Unlock()
			return ok && cur.turn == "" && cur.ended == turnID && cur.status != proto.StatusWorking && cur.status != proto.StatusBlocked && cur.failure == "" && !cur.interrupted && cur.plan == nil
		}, c.n)
}
