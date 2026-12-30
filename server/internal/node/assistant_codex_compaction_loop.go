package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

// ---- a turn whose compactions make no room (#10278) ----
//
// When what survives a compaction (instructions, tool declarations, the retained request) is already above the model's
// compaction limit, Codex compacts before every step, the next request is as large as the last, and the turn never
// ends: one recorded turn compacted 42 times in 31 minutes, each request after a compaction 166–173k tokens against a
// 124,518-token window. Codex reports both halves to the app-server's client: the compaction, and every request's
// usage with the model's window (thread/tokenUsage/updated).

const (
	// codexLoopInterruptTimeout bounds the interrupt the loop sends.
	codexLoopInterruptTimeout = 15 * time.Second
)

// stopCodexLoop interrupts the turn, as Stop does: its turn/completed then ends it with the loop's reason.
func (n *Node) stopCodexLoop(c *nodeassistant.CodexConn, input, window int64, model string) {
	n = ownerOf(c.Process(), n)
	n.logger.Printf("assistant codex %s: %d compactions in a row left the next request at %d of %d tokens on %s: stopping the turn",
		short(c.Process().ID()), nodeassistant.CodexFruitlessCompactions, input, window, model)
	ctx, cancel := context.WithTimeout(context.Background(), codexLoopInterruptTimeout)
	defer cancel()
	if err := c.Interrupt(ctx); err != nil {
		n.logger.Printf("assistant codex %s: stop the compaction loop: %v", short(c.Process().ID()), err)
		return
	}
	requestTaskSync(c.Process())
}

func (n *Node) leaveLoopingFallback(id, model string) {
	r := n.modelRecovery(id)
	if !assistantrecovery.Switched(r) || model == "" || r.To != model {
		return
	}
	n.logger.Printf("assistant %s: leaving fallback %s, whose window cannot hold the conversation", short(id), model)
	n.releaseModelRecovery(id, r.From)
}
