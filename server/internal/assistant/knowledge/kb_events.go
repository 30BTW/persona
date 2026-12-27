package knowledge

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type durableKBEventStore interface {
	AppendKBDurableEvents(context.Context, kbwire.EventStreamID, []kbwire.DurableEvent) error
	KBDurableEventFrontier(context.Context, kbwire.EventStreamID) (kbwire.EventPosition, error)
	KBDurableEventsAfter(context.Context, kbwire.EventStreamID, kbwire.EventPosition, int) ([]kbwire.DurableEvent, error)
	KBEventCheckpoint(context.Context, kbwire.EventStreamID, kbwire.EventConsumer) (kbwire.EventPosition, error)
	AdvanceKBEventCheckpoint(context.Context, kbwire.EventStreamID, kbwire.EventConsumer, kbwire.EventPosition) error
}

// reconcileSourceEvents mirrors one bounded page of file receipts. The file
// writer and connector cursor never wait for the database or an engine.
func (c *Component) reconcileSourceEvents(ctx context.Context, e *kb.Engine) (bool, error) {
	if e.Store.ReadOnly() {
		return false, nil
	}
	store, ok := c.host.Store().(durableKBEventStore)
	if !ok {
		return false, errors.New("source event database unavailable")
	}
	stream, last, err := e.Store.SourceEventHead()
	if err != nil || last == 0 {
		return false, err
	}
	frontier, err := store.KBDurableEventFrontier(ctx, stream)
	if err != nil {
		return false, err
	}
	// A file snapshot restored behind the DB is not a complete archive.
	if frontier > last {
		return false, kbwire.ErrSourceEventGap
	}
	if frontier == last {
		return false, nil
	}
	events, err := e.Store.SourceEventReceipts(frontier, kbwire.SourceEventPageMost)
	if err != nil {
		return false, err
	}
	if err := store.AppendKBDurableEvents(ctx, stream, events); err != nil {
		return false, err
	}
	return events[len(events)-1].Position < last, nil
}

// consumeSourceEvents delivers the events after a consumer's checkpoint. A successful callback must
// mean the consumer has durably settled that EventID, including an intentional
// rejection. A retry after a lost acknowledgement receives the same EventID.
// Consumers never change the source cursor and may stop independently.
func (c *Component) consumeSourceEvents(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, limit int, settle func(context.Context, kbwire.DurableEvent) error) (int, error) {
	if limit <= 0 || limit > kbwire.SourceEventPageMost || settle == nil {
		return 0, errors.New("invalid source event consumption")
	}
	store, ok := c.host.Store().(durableKBEventStore)
	if !ok {
		return 0, errors.New("source event database unavailable")
	}
	stream, last, err := e.Store.SourceEventHead()
	if err != nil || last == 0 {
		return 0, err
	}
	after, err := store.KBEventCheckpoint(ctx, stream, consumer)
	if err != nil {
		return 0, err
	}
	if after > last {
		return 0, kbwire.ErrSourceEventGap
	}
	if after == last {
		return 0, nil
	}
	// Reconcile outstanding appends and any missing DB positions before
	// reading; the independent lane does the same even without consumers.
	if _, err := c.reconcileSourceEvents(ctx, e); err != nil {
		return 0, err
	}
	events, err := store.KBDurableEventsAfter(ctx, stream, after, int(min(kbwire.EventPosition(limit), last-after)))
	if err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, kbwire.ErrSourceEventGap
	}
	n := 0
	for _, event := range events {
		if event.Position != after+1 || event.Position > last || event.StreamID != stream {
			return n, kbwire.ErrSourceEventGap
		}
		if err := ctx.Err(); err != nil {
			return n, err
		}
		if err := settle(ctx, event); err != nil {
			return n, err
		}
		if err := store.AdvanceKBEventCheckpoint(ctx, stream, consumer, event.Position); err != nil {
			return n, err
		}
		after = event.Position
		n++
	}
	return n, nil
}

// Run the DB reconciliation in its own lane. A failed or caught-up pass is
// retried at most once a minute; a backlog uses the next scheduled round.
func (c *Component) sourceEventsLane() *Lane {
	var due time.Time
	return &Lane{name: "source-events", run: func(ctx context.Context, e *kb.Engine) {
		if !c.MemoryRetainConfigured() || time.Now().Before(due) {
			return
		}
		if _, ok := c.host.Store().(durableKBEventStore); !ok {
			return
		}
		more, err := c.reconcileSourceEvents(ctx, e)
		if err != nil && ctx.Err() == nil {
			c.host.Logf("kb: source event reconciliation: %v", err)
		}
		if err != nil || !more {
			due = time.Now().Add(time.Minute)
		}
	}}
}

type kbNotice struct {
	event   string
	changed assistantwire.KBChanged
	source  string
}

type kbEventQueue struct {
	mu      sync.Mutex
	pending []kbNotice
	running bool
}

const kbEventLimit = 512

func (c *Component) kbChanged(change kb.Change) {
	c.kbQueueEvent(kbNotice{event: assistantwire.EventKBChanged,
		changed: assistantwire.KBChanged{Kind: change.Kind, ID: change.ID, What: change.What}})
}

func (c *Component) kbForgotten(source string) {
	c.kbQueueEvent(kbNotice{event: assistantwire.EventKBForgotten, source: source})
}

// kbQueueEvent keeps writes independent of a slow or disconnected bus. Identical pending invalidations coalesce;
// overload drops an older hint. These notifications are best effort, like the existing extension events.
func (c *Component) kbQueueEvent(n kbNotice) {
	if c.host.EventPublisher() == nil {
		return
	}
	q := &c.kb.events
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, old := range q.pending {
		if old == n {
			return
		}
	}
	if len(q.pending) >= kbEventLimit {
		q.pending = q.pending[1:]
	}
	q.pending = append(q.pending, n)
	if !q.running {
		q.running = true
		go c.kbSendEvents()
	}
}

func (c *Component) kbSendEvents() {
	publisher := c.host.EventPublisher()
	q := &c.kb.events
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		n := q.pending[0]
		q.pending = q.pending[1:]
		q.mu.Unlock()
		var params any = n.changed
		if n.event == assistantwire.EventKBForgotten {
			params = assistantwire.KBForgottenEvent{Source: n.source}
		}
		if publisher.KBEvent(n.event, params) != nil {
			c.host.Logf("kb: change notification could not be delivered")
		}
	}
}
