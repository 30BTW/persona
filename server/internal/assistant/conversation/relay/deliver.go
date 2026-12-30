package relay

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Delivery sends the messages of the queues, one of each receiver at a time. Every operation takes the lock once: Round
// decides what goes in now, Head hands it to its sender, who sends it without the lock, and Settle takes in what came of it.
type Delivery[M comparable, S any] struct {
	mu       sync.Locker
	queues   Queues[M]
	tries    *Attempts[M]
	sending  *Occupancy
	clock    func() time.Time
	gap, max time.Duration
}

// NewDelivery is the delivery of queues, which mu locks with tries and sending.
func NewDelivery[M comparable, S any](mu sync.Locker, queues Queues[M], tries *Attempts[M], sending *Occupancy, clock func() time.Time) Delivery[M, S] {
	return Delivery[M, S]{mu: mu, queues: queues, tries: tries, sending: sending, clock: clock}
}

// Every has a message that was not taken wait for gap before the next try. No try waits without one.
func (d Delivery[M, S]) Every(gap time.Duration) Delivery[M, S] { d.gap = gap; return d }

// Within has a message that waited for most go in before any newer one but the owner's, or one somebody waits for.
func (d Delivery[M, S]) Within(most time.Duration) Delivery[M, S] { d.max = most; return d }

// load is Queues.Load, and takes in what another writer took out (Attempts.forgetGone).
func (d Delivery[M, S]) load(ctx context.Context) bool {
	if !d.queues.Load(ctx) {
		return false
	}
	d.tries.forgetGone(d.queues.Lines())
	return true
}

// unlock ends an operation that can take a message out. The queues are by now as they stay: a save that failed has put back
// what it is to put back.
func (d Delivery[M, S]) unlock() {
	d.tries.forgetGone(d.queues.Lines())
	d.mu.Unlock()
}

// Waiting is what a feature knows of the messages that wait for one receiver.
type Waiting[M any] interface {
	To() string
	// ID is what msg keeps through every try.
	ID(msg M) string
	// Line is queue for its turn, one by one. What failed before is not its feature's to know.
	Line(queue []M, now time.Time) []Candidate
}

// Next is the message of queue that goes in next (Pick). The caller holds the lock.
func (d Delivery[M, S]) Next(w Waiting[M], queue []M, now time.Time) (at int, wait time.Duration) {
	line := w.Line(slices.Clone(queue), now)
	for i, msg := range queue {
		c := line[i]
		if c.passed = d.tries.isPassed(w.To(), msg); !c.atOnce {
			c.hold = max(c.hold, d.tries.wait(w.To(), c.id, msg, now, c.gate, d.gap))
		}
		line[i] = c
	}
	return Pick(line, now, d.max)
}

// Row is one receiver as a list shows it.
type Row[M any] interface {
	Waiting[M]
	// Projected reports whether the list shows only what stands for the receiver, and Back whether its computer is there
	// again since a try failed because it was away. Back is asked only when that decides something.
	Projected() bool
	Back() bool
	// Working reports whether the receiver is in a turn, and whether work goes on beside its turns.
	Working() (turn, beside bool)
	// InTurn reports, for a receiver in a turn, whether one of queue may go in there, and when the next one is due.
	InTurn(queue []M, now time.Time) (ready bool, due time.Duration)
	// Open reports whether a receiver that is in no turn takes messages, and if not how long until it is asked again, 0: a
	// list tells.
	Open(queue []M) (wait time.Duration, ok bool)
	// Renewed is msg brought up to date, before one of the queue is picked.
	Renewed(msg M, now time.Time) M
	// Closed reports whether the receiver takes nothing until somebody opens it; wait is what the pick came to.
	Closed(wait time.Duration) bool
	// Admit is the message that goes in when the one at at was picked, or how long until one does.
	Admit(queue []M, at int, now time.Time) (instead int, wait time.Duration, ok bool)
	// Goes hears that a message is on its way now.
	Goes()
}

// Turn is what Round decided about a receiver.
type Turn struct {
	due, inTurn, closed bool
	wait                time.Duration
}

// Due: its head is being sent now, and the caller has it sent. InTurn: a message may go in inside the receiver's turn.
// Closed: it takes nothing until it is opened. Wait is how long until it is looked at again, 0: a list tells.
func (t Turn) Due() bool           { return t.due }
func (t Turn) InTurn() bool        { return t.inTurn }
func (t Turn) Closed() bool        { return t.closed }
func (t Turn) Wait() time.Duration { return t.wait }

// Round decides for every row what goes in now, and returns that by row; none when nothing waits. seen hears first, under the
// lock, that the list the rows are from is here (Occupancy.Observe).
func (d Delivery[M, S]) Round(ctx context.Context, seen func(now time.Time), rows []Row[M]) []Turn {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.load(ctx) || len(*d.queues.Lines()) == 0 {
		return nil
	}
	now := d.clock()
	seen(now)
	turns := make([]Turn, len(rows))
	for i, row := range rows {
		turns[i] = d.turn(row, now)
	}
	return turns
}

func (d Delivery[M, S]) turn(row Row[M], now time.Time) Turn {
	to := row.To()
	queue := d.queues.Lines().of(to)
	if len(queue) == 0 || d.queues.Held(to) {
		return Turn{}
	}
	if wait := d.sending.TurnWait(to, now); wait > 0 {
		return Turn{wait: wait}
	}
	if !row.Projected() && (d.tries.projected[to] || row.Back()) {
		d.tries.listed(to) // what failed only because it was not there is tried at once
	}
	turn, beside := row.Working()
	if (turn || beside) && d.tries.stillWorking(to) {
		return Turn{} // not a poll: the first list without its old process's work is when to try again
	}
	if turn {
		ready, due := row.InTurn(slices.Clone(queue), now)
		return Turn{inTurn: ready, wait: due}
	}
	if wait, ok := row.Open(slices.Clone(queue)); !ok {
		return Turn{wait: wait}
	}
	refuses := d.tries.workEnded(to)
	for i, msg := range queue {
		queue[i] = row.Renewed(msg, now)
	}
	at, wait := d.Next(row, queue, now)
	if row.Closed(wait) {
		return Turn{closed: true} // no timer: the list that shows it open sends it
	}
	if at < 0 {
		return Turn{wait: wait}
	}
	at, wait, ok := row.Admit(slices.Clone(queue), at, now)
	if !ok {
		return Turn{wait: wait}
	}
	if refuses || d.tries.isPassed(to, queue[at]) {
		// It is the receiver that refused: picking another message than the one that failed must not try it twice in a gap.
		if wait := d.tries.receiverWait(to, row.ID(queue[at]), now, d.gap); wait > 0 {
			return Turn{wait: wait}
		}
	}
	Begin(d.sending, to, queue, at)
	row.Goes()
	return Turn{due: true}
}

// Head is the message that is being sent to to, as the queue has it now; false, and the send is given up: none is left.
// look sees it, and every queue, under the lock.
func (d Delivery[M, S]) Head(to string, look func(head M, queues map[string][]M)) (M, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	queue := d.queues.Lines().of(to)
	if len(queue) == 0 {
		d.sending.GiveUp(to, d.clock())
		var none M
		return none, false
	}
	look(queue[0], shown(all(d.queues)))
	return queue[0], true
}

// GiveUp lets go of a head that was not sent and stays as it is. again, under the lock, has it tried again after wait.
func (d Delivery[M, S]) GiveUp(to string, again func(wait time.Duration)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sending.GiveUp(to, d.clock())
	again(d.gap)
}

// Refused counts an error of the try of id, which the receiver did not take. judge hears, under the lock, how many in a row
// no retry mends (final), whether this one ends such a row, and the wait before it, and says how long the next one is.
func (d Delivery[M, S]) Refused(to, id string, final bool, judge func(finals int, ended bool, previous time.Duration, now time.Time)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	finals, ended, previous := d.tries.refused(to, id, final)
	judge(finals, ended, previous, d.clock())
}

// Gone counts an answer that the receiver of id, which was only projected, is gone, and reports whether that is still to be
// waited out: it was said fewer than most times.
func (d Delivery[M, S]) Gone(id string, most int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	set(&d.tries.gone, id, d.tries.gone[id]+1)
	return d.tries.gone[id] < most
}

// Stuck reports whether an earlier try of message id was told of or delivered it (Outcome.Told), and it is still in to's queue
// because its removal was not saved. One that was to leave without a word is not stuck: what comes of it next is news. So is
// one that left another way and waits again under its ID. When another writer took it out, that is seen the next time a
// Delivery or an Outbox reads the queues; a Receiver that puts it back before that finds it stuck still.
func (d Delivery[M, S]) Stuck(to, id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tries.stuck[to][id] != nil
}

// NoteDoubt, Doubted and Settled are those of Attempts for a sender, which does not hold the lock.
func (d Delivery[M, S]) NoteDoubt(id string, tried time.Time) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tries.NoteDoubt(id, tried)
}
func (d Delivery[M, S]) Doubted(id string) (since time.Time, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tries.Doubted(id)
}
func (d Delivery[M, S]) Settled(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tries.Settled(id)
}

// Woken has the messages that wait for to tried now, whichever failed last, and reports whether there are any.
func (d Delivery[M, S]) Woken(ctx context.Context, to string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.load(ctx) || len(d.queues.Lines().of(to)) == 0 {
		return false
	}
	d.tries.Woken(to)
	return true
}

// TurnSettling is told that a turn of to has just ended, before anybody who hears of it looks at the queue.
func (d Delivery[M, S]) TurnSettling(to string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.queues.Lines().of(to)) != 0 {
		d.sending.Settling(to, d.clock(), d.gap)
	}
}

// Sweeping is a feature's look at every queue, for messages that no list and no timer brings to their turn.
type Sweeping[M any] interface {
	// Stays reports whether msg stays in to's queue, and if not the receiver it waits for instead, "" for none.
	Stays(to string, msg M) (instead string, ok bool)
	Waiting(to string) Waiting[M]
	// Overdue reports whether to is looked at also while its whole queue is held.
	Overdue(to string) bool
	// Swept hears that every queue was gone through, before what changed is saved.
	Swept(queues map[string][]M)
}

// Sweep goes through every queue that is not held. It returns the receivers a message can go in to now, whether messages
// were taken out or moved, which is saved soon, and false when the state could not be read.
func (d Delivery[M, S]) Sweep(ctx context.Context, now time.Time, s Sweeping[M]) (due []string, changed, ok bool) {
	d.mu.Lock()
	defer d.unlock()
	if !d.load(ctx) {
		return nil, false, false
	}
	moved, changed := sift(d.queues, s.Stays)
	for to, queue := range all(d.queues) {
		if d.queues.Held(to) {
			continue
		}
		if at, _ := d.Next(s.Waiting(to), queue, now); at >= 0 || s.Overdue(to) {
			due = append(due, to)
		}
	}
	for to, msgs := range moved {
		w := s.Waiting(to)
		appendNew(d.queues, to, msgs, func(a, b M) bool { return w.ID(a) == w.ID(b) })
	}
	s.Swept(shown(all(d.queues)))
	if changed {
		d.queues.SaveSoon()
	}
	return due, changed, true
}

// hasID reports whether one of queue has id.
func hasID[M any](queue []M, id string, of func(M) string) bool {
	return slices.ContainsFunc(queue, func(m M) bool { return of(m) == id })
}
