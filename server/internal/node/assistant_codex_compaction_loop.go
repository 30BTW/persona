package node

import (
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

func (c *codexConn) compactedInTurn(manual bool) {
	c.mu.Lock()
	c.loop.NoteCompacted(manual, c.turnID)
	c.mu.Unlock()
}

func (c *codexConn) noteRequest(input, window int64, model string) {
	c.mu.Lock()
	stop := c.loop.NoteRequest(input, window, c.turnID, model)
	c.mu.Unlock()
	if stop {
		go c.stopCompactionLoop(input, window, model)
	}
}

func (c *codexConn) stopCompactionLoop(input, window int64, model string) {
	id := short(c.p.id)
	logf := c.p.ownerOr(c.n).logger.Printf
	nodeassistant.StopCodexCompactionLoop(id, input, window, model, logf, c.interrupt, c.requestTaskSync)
}

func (c *codexConn) endTurnLoop() (stop, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loop.EndTurn()
}

func (n *Node) leaveLoopingFallback(id, model string) {
	r := n.modelRecovery(id)
	if !assistantrecovery.Switched(r) || model == "" || r.To != model {
		return
	}
	n.logger.Printf("assistant %s: leaving fallback %s, whose window cannot hold the conversation", short(id), model)
	n.releaseModelRecovery(id, r.From)
}

func (c *codexConn) turnModel() string {
	c.p.mu.Lock()
	model := c.p.model.Model
	c.p.mu.Unlock()
	if model != "" {
		return model
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.speedModel
}
