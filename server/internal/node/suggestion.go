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
		if p.PromptSuggestionPauseEligible() {
			sends = append(sends, p.Control)
		}
	}
	n.mu.Unlock()
	nodeassistant.PauseClaudePromptSuggestions(paused, sends)
}

func (n *Node) LogSuggestion(format string, args ...any) { n.logf(format, args...) }

// noteStatus follows the status of a Claude Code terminal and answers the suggestion to show.
func (n *Node) noteStatus(id, pane, status string) string {
	var poke func()
	if n.events != nil {
		poke = func() { n.events.Poke(false) }
	}
	return n.listPolicy.Suggestions().NoteTerminalStatus(id, pane, status, suggestReads, func(ctx context.Context, p string) (string, error) {
		return n.readPaneANSI(ctx, p, "visible", 60)
	}, poke)
}

func (n *Node) claudePromptSuggestionsWanted(ctx context.Context, launcher, origin string, isolated, router, spare, tui bool, round spawnRound, exec modelExecution) bool {
	v := n.claudeV.cached()
	if v == "" && ctx != nil {
		v = n.claudeV.get(ctx)
	}
	return nodeassistant.ClaudePromptSuggestionsWanted(n.listPolicy.Suggestions().Enabled(), launcher, origin, isolated, router, spare, tui, round.anchor != "", exec.SupervisionRole, exec.Source.Routine, v)
}

func (n *Node) armClaudePromptSuggestionWait(p *nodeassistant.Process) {
	if p == nil || !p.PromptSuggestionsEnabled() {
		return
	}
	if p.ClaudePromptSuggestionEligible() {
		n.listPolicy.Suggestions().ArmClaudeWait(p.ID(), 0, n)
	}
}

func (n *Node) recordClaudePromptSuggestion(p *nodeassistant.Process, raw string) {
	if p == nil {
		return
	}
	if p.ClaudePromptSuggestionEligible() {
		n.listPolicy.Suggestions().Set(p.ID(), raw, n)
	}
}

func (n *Node) maybeSampleCodexAssistant(p *nodeassistant.Process, c *nodeassistant.CodexConn, threadID, turnID string, turnOK bool) {
	if p == nil || c == nil {
		return
	}
	unsupported, hasAsks := c.SampleState()
	if !p.CodexAssistantSampleEligible(turnOK, threadID, turnID, unsupported, hasAsks) {
		return
	}
	n.listPolicy.Suggestions().StartCodexSample(p.ID(), c, threadID, turnID, c.MarkSampleUnsupported, p.CodexSampleIdle, n)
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
	c.n.listPolicy.Suggestions().StartCodexSample(t.publicID, wire, t.id, turnID,
		func() { c.mu.Lock(); c.sampleUnsupported = true; c.mu.Unlock() },
		func() bool {
			c.mu.Lock()
			cur, ok := c.threads[t.id]
			c.mu.Unlock()
			return ok && cur.turn == "" && cur.ended == turnID && cur.status != proto.StatusWorking && cur.status != proto.StatusBlocked && cur.failure == "" && !cur.interrupted && cur.plan == nil
		}, c.n)
}
