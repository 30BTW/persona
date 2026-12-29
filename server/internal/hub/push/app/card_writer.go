package app

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CardQueueSize bounds the waiting metadata across all managers and transports.
const CardQueueSize = 1024

type cardWrite struct {
	manager, key string
	attempt      assistantwire.CardAttempt
}

// CardWriter serializes best-effort transport history for one hub. Admission
// never waits for capacity, a database operation, a logger or a snapshot pause.
type CardWriter struct {
	store   CardStore
	gate    WriteGate
	logf    func(string, ...any)
	queue   chan cardWrite
	resume  chan struct{}
	done    chan struct{}
	cancel  context.CancelFunc
	dropped atomic.Uint64
	mu      sync.Mutex
	closed  bool
}

func NewCardWriter(store CardStore, gate WriteGate, logf func(string, ...any)) *CardWriter {
	if store == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &CardWriter{
		store: store, gate: gate, logf: logf, cancel: cancel,
		queue: make(chan cardWrite, CardQueueSize), resume: make(chan struct{}, 1), done: make(chan struct{}),
	}
	go w.run(ctx)
	return w
}

func (w *CardWriter) enqueue(row cardWrite) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	select {
	case w.queue <- row:
	default:
		w.dropped.Add(1)
	}
}

func (w *CardWriter) reportDrops() {
	if n := w.dropped.Swap(0); n > 0 && w.logf != nil {
		w.logf("push: card delivery queue full, dropped %d attempts", n)
	}
}

func (w *CardWriter) run(ctx context.Context) {
	defer close(w.done)
	defer w.cancel()
	defer w.reportDrops()
	for row := range w.queue {
		w.reportDrops()
		for ctx.Err() == nil {
			release, ok := w.gate.Acquire(ctx)
			if !ok {
				select {
				case <-ctx.Done():
					return
				case <-w.resume:
					continue
				}
			}
			write, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := w.store.AppendCardDelivery(write, row.manager, row.key, row.attempt)
			cancel()
			release()
			if err != nil && w.logf != nil {
				w.logf("push: could not persist card transport result")
			}
			break
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// Resume wakes the writer after a snapshot. A buffered signal covers a
// concurrent resume between a refused acquisition and the wait.
func (w *CardWriter) Resume() {
	if w == nil {
		return
	}
	select {
	case w.resume <- struct{}{}:
	default:
	}
}

// Close seals admission and drains accepted attempts before the database closes.
// The shutdown deadline cancels an in-flight insert or a paused writer.
func (w *CardWriter) Close(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		w.cancel()
		return ctx.Err()
	}
}
