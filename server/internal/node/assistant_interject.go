package node

import (
	"context"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// Root process-bound adapters for assistant mid-turn interjection (#3278, #4883); the pure version,
// predicate and prompt-note helpers live in internal/node/assistant/interject.go.

// backgroundForeground moves what p runs in the foreground (Bash commands, subagents) to the background. Best effort:
// the message is in already, and a refusal only means it waits for the next tool boundary as before.
func (n *Node) backgroundForeground(p *nodeassistant.Process) {
	go func() {
		if err := p.Control(context.Background(), map[string]any{"subtype": "background_tasks"}); err != nil {
			n.logf("assistant %s: move foreground work to the background for a message: %v", short(p.ID()), err)
			return
		}
		n.logger.Printf("assistant %s: a message came while it answered: foreground work moved to the background", short(p.ID()))
	}()
}
