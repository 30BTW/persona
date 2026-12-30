// Package reports owns the changes of tasks waiting for the bot's next card: the latest one of each task, how often in
// a row its turns were cut off, the timer that sends them, and their order, retries and limits. What a card says and
// whether a change is worth one is the sender's, the assistant.
//
//persona:layer application
package reports

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a report says of its task, in the order a card lists them after the decisions.
const (
	Needs       = "needs"
	Failed      = "failed"
	Interrupted = "interrupted"
	Done        = "done"
	Closed      = "closed"
)

var order = map[string]int{Needs: 0, Failed: 1, Interrupted: 2, Done: 3, Closed: 4}

// StuckAfter is how many interrupted turns in a row, with no finished one between, make a task stuck.
const StuckAfter = 3

const (
	// defaultDelay is how long a change waits for others before the card goes out.
	defaultDelay = time.Minute
	// defaultRetry is how long a batch the chat could not take waits before it is sent again. maxRetries caps the
	// retries after the first attempt: then the batch is given up and logged, so a dead transport cannot pin the queue
	// (and terminal reports) forever.
	defaultRetry = 30 * time.Second
	maxRetries   = 3
)

// Report is one task's latest change, as a copy.
type Report struct {
	todo    string
	state   string
	machine string // a name
	session [2]string
	text    string
	ask     *proto.Interaction
	at      time.Time // when it was queued (Add)
	tries   int       // sends already attempted for this change (0: the first send is pending)
	cuts    int       // interrupted turns in a row so far, this one included (interrupted only)
	cutOff  bool      // these cuts make the task stuck: the one reaching StuckAfter, or a later one replacing it unsent
	askOnly bool      // the card already went out; retry only its unattempted decision card
}

// New is the change of task todo to state, told by text; ask is what it asks of the owner (Needs), nil for nothing.
func New(todo, state, text string, ask *proto.Interaction) Report {
	return Report{todo: todo, state: state, text: text, ask: ask}
}

// By is r of the Agent session on a machine called name.
func (r Report) By(name string, session [2]string) Report {
	r.machine, r.session = name, session
	return r
}

// AskAgain is r whose card went out without its decision's own card.
func (r Report) AskAgain() Report {
	r.askOnly = true
	return r
}

// Todo is the task's id.
func (r Report) Todo() string { return r.todo }

// Is reports whether the change is to state.
func (r Report) Is(state string) bool { return r.state == state }

// State is what the change says of the task.
func (r Report) State() string { return r.state }

// Machine is the name of the computer its Agent runs on.
func (r Report) Machine() string { return r.machine }

// Session is its Agent's machine and session.
func (r Report) Session() [2]string { return r.session }

// Text is what happened, in the Agent's words or the reason.
func (r Report) Text() string { return r.text }

// Ask is what it asks of the owner, nil for nothing.
func (r Report) Ask() *proto.Interaction { return r.ask }

// Cuts is how many turns in a row were cut off, this one included.
func (r Report) Cuts() int { return r.cuts }

// OnlyAsks reports whether only its decision's own card is left to send.
func (r Report) OnlyAsks() bool { return r.askOnly }

// Ends reports whether it tells how the task ended: closed, or not started.
func (r Report) Ends() bool { return r.state == Closed || r.state == Failed }

// Stuck reports whether the task's goal is stuck: it did not start, or its turns were cut off StuckAfter times in a row
// (told once, on the turn that makes it so).
func (r Report) Stuck() bool { return r.state == Failed || r.state == Interrupted && r.cutOff }

// Sort puts list in the order a card shows it, stable across a repost.
func Sort(list []Report) {
	slices.SortStableFunc(list, func(a, b Report) int {
		return cmp.Or(cmp.Compare(order[a.state], order[b.state]), a.at.Compare(b.at), cmp.Compare(a.todo, b.todo))
	})
}

// Sender sends what the queue gathered.
type Sender interface {
	// SendReports sends batch and returns what has to go out later. tried says that sending was tried, which counts
	// towards giving up.
	SendReports(batch []Report) (left []Report, tried bool)
	// ReportsStopped reports whether tasks stopped for good: nothing is sent any more.
	ReportsStopped() bool
	Logf(format string, args ...any)
}

// Queue is the changes waiting for the next card.
type Queue struct {
	sender       Sender
	delay, retry time.Duration
	timer        taskapp.StoppableTimer
	// sending is held for a whole send: a later timer must not take a batch while a post is still in flight, or a
	// failed one could not be merged with the newer changes. It is taken before mu.
	sending sync.Mutex
	mu      sync.Mutex
	pending map[string]*Report // by to-do id
	cuts    map[string]int     // by to-do id: interrupted turns in a row (a finished or closed one resets it)
}

// NewQueue sends through sender after delay, and again after retry; 0 for the usual ones.
func NewQueue(sender Sender, delay, retry time.Duration) *Queue {
	return &Queue{sender: sender, delay: cmp.Or(delay, defaultDelay), retry: cmp.Or(retry, defaultRetry),
		pending: map[string]*Report{}, cuts: map[string]int{}}
}

// Add has r wait for the next card in place of the task's earlier change. Its time is taken under the lock, so that of
// two changes the one queued later is the newer one (requeue).
func (q *Queue) Add(r Report) {
	q.mu.Lock()
	defer q.mu.Unlock()
	r.at = time.Now()
	switch r.state {
	case Interrupted:
		q.cuts[r.todo]++
		r.cuts = q.cuts[r.todo]
		prev := q.pending[r.todo]
		r.cutOff = r.cuts == StuckAfter || prev != nil && prev.cutOff // a stuck card still unsent is not lost
	case Done, Closed:
		delete(q.cuts, r.todo)
	}
	q.pending[r.todo] = &r
	if !q.sender.ReportsStopped() {
		q.timer.Arm(q.delay, q.send)
	}
}

// Close turns task todo's finished turn still waiting for the card into its closing, which keeps what the Agent said;
// false when none waits.
func (q *Queue) Close(todo string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	cur := q.pending[todo]
	if cur == nil || cur.state != Done {
		return false
	}
	cur.state = Closed
	return true
}

// Drop forgets task todo's change still waiting: another card tells how it ended.
func (q *Queue) Drop(todo string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.pending, todo)
}

func (q *Queue) send() {
	q.sending.Lock()
	defer q.sending.Unlock()
	q.mu.Lock()
	batch := make([]Report, 0, len(q.pending))
	for _, r := range q.pending {
		batch = append(batch, *r)
	}
	clear(q.pending)
	q.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	q.requeue(q.sender.SendReports(batch))
}

// requeue puts back what could not be delivered for a short-delayed retry. A newer change of the same task that arrived
// while the send was in flight stands. Whatever is pending afterwards, put back or newly arrived, gets one timer.
func (q *Queue) requeue(left []Report, tried bool) {
	if len(left) == 0 {
		return
	}
	var gaveUp []string
	q.mu.Lock()
	for _, r := range left {
		if cur := q.pending[r.todo]; cur != nil && cur.at.After(r.at) {
			if r.cutOff && cur.state == Interrupted {
				cur.cutOff = true // the newer cut still tells the stuck task the failed batch carried
			}
			continue
		}
		if tried {
			if r.tries >= maxRetries {
				gaveUp = append(gaveUp, r.todo)
				continue
			}
			r.tries++
		}
		q.pending[r.todo] = &r
	}
	if !q.sender.ReportsStopped() && len(q.pending) > 0 {
		q.timer.Replace(q.retry, q.send)
	}
	q.mu.Unlock()
	for _, id := range gaveUp {
		q.sender.Logf("bots: report: giving up task %s after %d failed sends", id, maxRetries+1)
	}
}

// Stop sends nothing from now on and drops what waits, waiting for no send under way (Wait).
func (q *Queue) Stop() {
	q.timer.Stop()
	q.mu.Lock()
	dropped := len(q.pending)
	clear(q.pending)
	q.mu.Unlock()
	if dropped > 0 {
		q.sender.Logf("bots: report: stopped with %d report(s) pending (dropped)", dropped)
	}
}

// Wait waits for a send under way once Stop was called.
func (q *Queue) Wait() { q.timer.Wait() }
