package cardbook

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Sessions is the turn fact the clarification flow reads under the card lock C. The session list lock L is taken
// inside C and never the other way round.
type Sessions interface {
	OnTurn(machine, session string) bool
}

// Publications is the published-state fact WaitKey reads under C.
type Publications interface {
	Published(machine, session string) (fleetstate.Mark, bool)
}

// Rungs projects the published state for the rung keys an overdue batch needs, under one short L hold.
type Rungs interface {
	RungStates(keys map[[2]string]struct{}) map[[2]string]string
}

// Plans is the read-only/last-mode fact an approved plan answer reads under C.
type Plans interface {
	PlanState(machine, session string) (readOnly bool, mode string)
}

// ListWriter swaps the session-list snapshot after the card recheck, still under C.
type ListWriter interface {
	KeepObserved(o fleetinventory.Observation)
}

// WaitingOf are the IDs of the cards session waits on, and the state published for it, at one moment: a schedule that
// saw a card go before the state followed would take the session for free.
func (b *Book) WaitingOf(machine, session string, sessions Publications) (ids []string, state string, at time.Time, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, c := range b.cards {
		if c.ix.SessionID == session {
			ids = append(ids, id)
		}
	}
	mark, ok := sessions.Published(machine, session)
	return ids, mark.State(), mark.At(), ok
}

const (
	stateWorking  = proto.StateWorking
	stateNeedsYou = proto.StateNeedsYou
)
