package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// ClosedSessionInteraction reports whether an interaction for a closed agent session must be suppressed. When an
// open item owns the session, its suppression is cleared so the interaction can be processed. The check and the
// clear happen under the items' lock in one operation; the queue keeps its own lock inside it.
func (b *Book) ClosedSessionInteraction(machineID, sessionID string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := record.OfAgentSession(b.items, sessionID)
	suppressed := false
	if it != nil {
		suppressed = !it.Open()
	} else {
		suppressed = b.stops.IsSuppressed(machineID, sessionID, now)
	}
	if it != nil && it.Open() {
		b.stops.Unsuppress(machineID, sessionID)
	}
	return suppressed
}
