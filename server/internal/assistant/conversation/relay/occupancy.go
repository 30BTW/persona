package relay

import (
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Occupancy is which receivers a message is being sent to. While one is, the head of its queue belongs to that send:
// nothing takes it out, rewrites it or goes before it. The lock of the relay state guards it. The zero value has none.
type Occupancy struct {
	sending map[string]bool
	turns   turns
}

// Begin has the message at at of to's queue sent now: it becomes the head, in place.
func Begin[M any](o *Occupancy, to string, queue []M, at int) {
	msg := queue[at]
	copy(queue[1:at+1], queue[:at])
	queue[0] = msg
	set(&o.sending, to, true)
	o.turns.begin(to)
}

// Sending reports whether the head of to's queue is being sent.
func (o *Occupancy) Sending(to string) bool { return o.sending[to] }

// All is a copy of the receivers whose head is being sent.
func (o *Occupancy) All() map[string]bool { return maps.Clone(o.sending) }

// Release lets go of the head.
func (o *Occupancy) Release(to string) { delete(o.sending, to) }

// GiveUp lets go of a head that was not sent, or that stays as it is.
func (o *Occupancy) GiveUp(to string, now time.Time) {
	o.Release(to)
	o.turns.end(to, false, now, 0)
}

// Settling notes that to's turn has just ended, before anybody who hears of it looks at the queue.
func (o *Occupancy) Settling(to string, now time.Time, limit time.Duration) {
	o.turns.settling(to, now, limit)
}

// Observe takes in a list: the turn a message started may begin and end before its sender hears that it was taken.
func (o *Occupancy) Observe(list []proto.Session, now time.Time) { o.turns.observe(list, now) }

// TurnEnded reports whether the turn that the message sent to to started is over already. awaited: the next message waits
// until a list shows that turn, for at most limit (TurnWait).
func (o *Occupancy) TurnEnded(to string, awaited bool, now time.Time, limit time.Duration) bool {
	return o.turns.end(to, awaited, now, limit)
}

// TurnWait is how long the next message still waits for a list with the turn the last one started.
func (o *Occupancy) TurnWait(to string, now time.Time) time.Duration {
	return o.turns.remaining(to, now)
}
