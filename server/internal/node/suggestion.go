package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

var suggestReads = []time.Duration{0, 2 * time.Second, 5 * time.Second, 10 * time.Second}

func (n *Node) SuggestionEligible(id string) bool {
	n.mu.Lock()
	watched := n.watchBook.ActiveValue(id) != nil || n.watchBook.WaitingValue(id) != nil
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
