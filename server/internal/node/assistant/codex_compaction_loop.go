package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	CodexFruitlessCompactions = 2
	CodexNoRoomPercent        = 90
	CodexLoopInterruptTimeout = 15 * time.Second
)

// CodexCompactionLoop tracks fruitless automatic compactions within one Codex turn (#10278).
// Callers guard access with codexConn.mu.
type CodexCompactionLoop struct {
	compacted bool
	fruitless int
	stop      string
	model     string
}

// NoteCompacted marks an automatic compaction in an active turn.
func (l *CodexCompactionLoop) NoteCompacted(manual bool, activeTurn string) {
	if !manual && activeTurn != "" {
		l.compacted = true
	}
}

// NoteRequest evaluates post-compaction token usage and reports whether the turn should stop.
func (l *CodexCompactionLoop) NoteRequest(input, window int64, activeTurn, model string) bool {
	if input <= 0 || window <= 0 || !l.compacted || activeTurn == "" {
		return false
	}
	l.compacted = false
	if input*100 < window*CodexNoRoomPercent {
		l.fruitless = 0
		return false
	}
	l.fruitless++
	if l.fruitless >= CodexFruitlessCompactions && l.stop == "" {
		l.stop = i18n.T(i18n.Default, "node-codex-assistant.compaction_loop_stopped")
		l.model = model
		return true
	}
	return false
}

// StopReason returns the stop reason set for the active turn, or "" if none.
func (l *CodexCompactionLoop) StopReason() string { return l.stop }

// EndTurn returns the stop reason and model and resets the tracker for the next turn.
func (l *CodexCompactionLoop) EndTurn() (stop, model string) {
	stop, model = l.stop, l.model
	*l = CodexCompactionLoop{}
	return stop, model
}

// Reset clears the tracker at the start of a new turn.
func (l *CodexCompactionLoop) Reset() { *l = CodexCompactionLoop{} }

// StopCodexCompactionLoop logs the loop, interrupts the turn, and triggers a task inventory sync.
func StopCodexCompactionLoop(shortID string, input, window int64, model string, logf func(string, ...any), interrupt func(context.Context) error, syncTasks func() <-chan struct{}) {
	logf("assistant codex %s: %d compactions in a row left the next request at %d of %d tokens on %s: stopping the turn",
		shortID, CodexFruitlessCompactions, input, window, model)
	ctx, cancel := context.WithTimeout(context.Background(), CodexLoopInterruptTimeout)
	defer cancel()
	if err := interrupt(ctx); err != nil {
		logf("assistant codex %s: stop the compaction loop: %v", shortID, err)
		return
	}
	syncTasks()
}
