package relay

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// turns separates acceptance of a queued input from the first list that
// shows its turn. Session updates and the turn-settled callback can both see
// the same idle row. The caller holds the relay lock throughout each operation.
type turns struct {
	bySession map[string]drainTurn
	settled   map[string]time.Time
}

type drainTurn struct {
	started, finished bool
	waitUntil         time.Time
}

// settling records a real working-to-idle edge before either of its two
// callbacks runs. Plain idle snapshots used to drain a backlog have no edge.
func (d *turns) settling(id string, now time.Time, limit time.Duration) {
	if d.settled == nil {
		d.settled = make(map[string]time.Time)
	}
	d.settled[id] = now.Add(limit)
}

// begin tracks a send, including a fast turn that starts and ends during the RPC.
func (d *turns) begin(id string) {
	if d.bySession == nil {
		d.bySession = make(map[string]drainTurn)
	}
	d.bySession[id] = drainTurn{}
}

// observe sees even working updates coalesced before the next queue drain.
func (d *turns) observe(list []proto.Session, now time.Time) {
	for id, until := range d.settled {
		if !now.Before(until) {
			delete(d.settled, id)
		}
	}
	if len(d.bySession) == 0 {
		return
	}
	for id, turn := range d.bySession {
		if !turn.waitUntil.IsZero() && !now.Before(turn.waitUntil) {
			delete(d.bySession, id)
		}
	}
	for i := range list {
		row := &list[i]
		id := row.SessionID
		turn, ok := d.bySession[id]
		if !ok {
			continue
		}
		if row.Status == proto.StatusWorking || row.Starting {
			if !turn.waitUntil.IsZero() {
				delete(d.bySession, id) // the ordinary busy gate takes over
				continue
			}
			turn.started, turn.finished = true, false
		} else if turn.started {
			turn.finished = true
		}
		d.bySession[id] = turn
	}
}

// end reports a completed fast turn. Once an input was accepted, bound the
// wait for its working edge so a dropped update cannot strand its successor.
func (d *turns) end(id string, waitForStart bool, now time.Time, limit time.Duration) bool {
	turn, tracked := d.bySession[id]
	if tracked && waitForStart && !turn.started && d.settled[id].After(now) {
		delete(d.settled, id)
		turn.waitUntil = now.Add(limit)
		d.bySession[id] = turn
	} else {
		delete(d.bySession, id)
	}
	return turn.finished
}

// remaining returns the retry delay for an idle row that predates the new turn.
func (d *turns) remaining(id string, now time.Time) time.Duration {
	return max(0, d.bySession[id].waitUntil.Sub(now))
}
