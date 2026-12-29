package relay

import "time"

// Candidate is what decides the turn of one waiting message. Whoever knows the message says what it is.
type Candidate struct {
	id                                   string
	rank                                 int
	since                                time.Time
	hold, gate                           time.Duration
	passed, atOnce, owner, waits, urgent bool
}

// NewCandidate is the message id, which waits since since. Of two that nothing else tells apart, the lower rank goes first.
func NewCandidate(id string, rank int, since time.Time) Candidate {
	return Candidate{id: id, rank: rank, since: since}
}

// Hold: it may not go in for hold. Gate: nor does its receiver take any like it for gate, unless it goes AtOnce, whatever
// failed before.
func (c Candidate) Hold(hold time.Duration) Candidate { c.hold = max(c.hold, hold); return c }
func (c Candidate) Gate(gate time.Duration) Candidate { c.gate = gate; return c }
func (c Candidate) AtOnce(is bool) Candidate          { c.atOnce = is; return c }

// Owner: it is the owner's own word. Awaited: somebody waits for it. Urgent: it was sent as urgent.
func (c Candidate) Owner(is bool) Candidate   { c.owner = is; return c }
func (c Candidate) Awaited(is bool) Candidate { c.waits = is; return c }
func (c Candidate) Urgent(is bool) Candidate  { c.urgent = is; return c }

// before reports whether c goes in ahead of picked, which waits before it in the queue.
func (c Candidate) before(picked Candidate, aged func(Candidate) bool) bool {
	switch {
	case c.owner != picked.owner:
		return c.owner
	case (c.waits || picked.waits) && c.rank != picked.rank:
		return c.rank < picked.rank
	case aged(c) || aged(picked):
		// The oldest goes first once anything waited too long: steady urgent work never starves the rest.
		return aged(c) && (!aged(picked) || c.since.Before(picked.since))
	case c.urgent != picked.urgent:
		return c.urgent
	}
	return c.rank < picked.rank
}

// Pick is the message that goes in next, -1 when all are held, and then how long until the first may go in. One that could
// not go in at the last try lets the others go first, for at most maxWait.
func Pick(queue []Candidate, now time.Time, maxWait time.Duration) (at int, wait time.Duration) {
	aged := func(c Candidate) bool { return !c.since.IsZero() && now.Sub(c.since) >= maxWait }
	at, passed := -1, -1
	for i, c := range queue {
		switch {
		case c.hold > 0:
			if wait == 0 || c.hold < wait {
				wait = c.hold
			}
		case c.passed && !aged(c):
			if passed < 0 {
				passed = i
			}
		case at < 0 || c.before(queue[at], aged):
			at = i
		}
	}
	if at < 0 {
		at = passed
	}
	if at >= 0 {
		wait = 0
	}
	return at, wait
}
