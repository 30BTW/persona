package relay

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Receiver is one conversation messages wait for. Its operations hold the lock of the relay state from the first look at
// it to the last save.
type Receiver[M any] struct {
	mu   sync.Locker
	book Book[M]
}

// NewReceiver is the receiver of book, whose state mu locks.
func NewReceiver[M any](mu sync.Locker, book Book[M]) Receiver[M] {
	return Receiver[M]{mu: mu, book: book}
}

// Book is one receiver's part of the saved relay state.
type Book[M any] interface {
	// Load reads the state unless it is in memory, and reports whether it is now.
	Load(ctx context.Context) bool
	// DropExpired takes away the quiet messages kept past their time.
	DropExpired()
	// Same reports whether queued is msg, by what a message keeps through every try and restart.
	Same(queued, msg M) bool
	// Lines are the queues of all receivers, with what waits to be sent To this one. Quiet is what is kept for it without
	// waking it.
	Lines() *Lines[M]
	To() string
	Quiet() []M
	SetQuiet(quiet []M)
	// Queued is msg as it waits as the depth-th message of the queue, from now on.
	Queued(msg M, depth int) M
	// Tier is msg's place among those that wait: a lower one goes first. Tried reports whether msg was ever sent, or stays
	// only until it is known whether it arrived: then nothing goes before it.
	Tier(msg M) int
	Tried(msg M) bool
	// Sending reports whether the first message of the queue is being sent.
	Sending() bool
	// Busy reports whether a send into the receiver is under way: it may be taking the quiet messages along.
	Busy() bool
	// Reserved reports whether another send has set any of quiet aside to take along.
	Reserved(quiet []M) bool
	// OwnRows reports whether quiet messages have rows of their own. Save leaves those out.
	OwnRows() bool
	Save() error
	// DeleteRows and UpdateRows write the quiet messages' own rows, and report whether they are saved.
	DeleteRows(quiet []M) bool
	UpdateRows(quiet []M) bool
	// SaveReleased saves the state, deletes the rows of quiet and cancels their wakes, in one transaction.
	SaveReleased(ctx context.Context, quiet []M) error
	// Reload has the state read again before its next use: what is in memory may not be what is stored.
	Reload()
}

func holds[M any](b Book[M], msg M) bool {
	return slices.ContainsFunc(queueOf(b), func(queued M) bool { return b.Same(queued, msg) })
}

// Put sets the list of key in lists. An empty list leaves no entry.
func Put[K comparable, M any](lists *map[K][]M, key K, list []M) {
	switch {
	case len(list) == 0:
		delete(*lists, key)
	case *lists == nil:
		*lists = map[K][]M{key: list}
	default:
		(*lists)[key] = list
	}
}

const (
	// retryAfter is when a wake that could not be saved, or whose sender has too many messages waiting, is tried again.
	retryAfter = 5 * time.Second
	// busyDelay is how long a due wake waits for the send under way.
	busyDelay = 2 * time.Second
)
