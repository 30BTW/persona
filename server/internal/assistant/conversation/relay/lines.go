package relay

import (
	"encoding/json"
	"iter"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay/internal/door"
)

// Lines is what waits for each receiver. It is saved as the lists of messages by receiver. Its feature keeps it with the rest
// of the state, and only the operations of this package put a message in, change one or take one out.
type Lines[M any] map[string]Line[M]

// Line is the queue of one receiver.
type Line[M any] struct{ queue []M }

func (l Line[M]) MarshalJSON() ([]byte, error)     { return json.Marshal(l.queue) }
func (l *Line[M]) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &l.queue) }

// CloneWith is l with its messages cloned by deep, which copies any value (relayrows).
func (l Line[M]) CloneWith(deep func(any) any) any {
	queue, _ := deep(l.queue).([]M)
	return Line[M]{queue: queue}
}

// Of is a copy of what waits for to.
func (l Lines[M]) Of(to string) []M { return slices.Clone(l[to].queue) }

// Waiting is how many messages wait for to.
func (l Lines[M]) Waiting(to string) int { return len(l[to].queue) }

// Each goes through copies of the queues, by receiver.
func (l Lines[M]) Each() iter.Seq2[string, []M] {
	return func(yield func(string, []M) bool) {
		for to := range l {
			if !yield(to, l.Of(to)) {
				return
			}
		}
	}
}

// Mended has every message as mend has it, once the state was read and before anything looks at it.
func (l Lines[M]) Mended(mend func(to string, msg M) M) {
	for to, line := range l {
		for i, msg := range line.queue {
			line.queue[i] = mend(to, msg)
		}
	}
}

func (l *Lines[M]) of(to string) []M { return (*l)[to].queue }
func (l *Lines[M]) put(to string, queue []M) {
	if len(queue) == 0 {
		delete(*l, to)
		return
	}
	l.set(to, queue)
}
func (l *Lines[M]) set(to string, queue []M) {
	if *l == nil {
		*l = Lines[M]{}
	}
	(*l)[to] = Line[M]{queue: queue}
}

// Open and Put are for relaytest.
func (l Lines[M]) Open(_ door.Key, to string) []M        { return l.of(to) }
func (l *Lines[M]) Put(_ door.Key, to string, queue []M) { l.set(to, queue) }

// queuesOf are the queues themselves in a map of their own, and store has l hold those of queues.
func (l Lines[M]) queuesOf() map[string][]M {
	if l == nil {
		return nil
	}
	out := make(map[string][]M, len(l))
	for to, line := range l {
		out[to] = line.queue
	}
	return out
}
func (l *Lines[M]) store(queues map[string][]M) {
	if queues == nil {
		*l = nil
		return
	}
	*l = make(Lines[M], len(queues))
	for to, queue := range queues {
		l.set(to, queue)
	}
}

// shown is queues with a copy of each, for a feature to look at.
func shown[M any](queues map[string][]M) map[string][]M {
	out := make(map[string][]M, len(queues))
	for to, queue := range queues {
		out[to] = slices.Clone(queue)
	}
	return out
}

// lines is what lends the queues to an operation, all for every receiver and lined for one.
type lines[M any] interface{ Lines() *Lines[M] }
type lined[M any] interface {
	lines[M]
	To() string
}

func all[M any](q lines[M]) map[string][]M            { return q.Lines().queuesOf() }
func setAll[M any](q lines[M], queues map[string][]M) { q.Lines().store(queues) }
func queueOf[M any](q lined[M]) []M                   { return q.Lines().of(q.To()) }
func setQueue[M any](q lined[M], queue []M)           { q.Lines().put(q.To(), queue) }
