package assistant

// The connection-facing wrappers around CodexCompactionLoop. The loop state itself is in codex_compaction_loop.go;
// CodexConn.mu serializes access.

// CompactedInTurn notes an automatic compaction in the turn running; the next request's usage says whether it made
// room. The user's own compaction (manual) runs no turn of theirs and is not counted.
func (c *CodexConn) CompactedInTurn(manual bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loop.NoteCompacted(manual, c.turnID)
}

// NoteRequest reads a request's usage (thread/tokenUsage/updated) and reports whether the loop should stop the turn.
func (c *CodexConn) NoteRequest(input, window int64, model string) (stop bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loop.NoteRequest(input, window, c.turnID, model)
}

// EndTurnLoop is the reason the loop stopped the turn ending now, "" when it did not, and the model it ran on.
func (c *CodexConn) EndTurnLoop() (stop, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loop.EndTurn()
}

// TurnModel is the model the turn running is on: the one the node started the process with, else the one Codex last
// said the thread runs (a launcher default).
func (c *CodexConn) TurnModel() string {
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
