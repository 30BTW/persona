package relay

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/rpc"
)

// What Release answers when a send into the receiver is under way, or has set the quiet messages aside.
var (
	ErrInFlight error = &rpc.Error{Code: "conflict", Message: "relay delivery is already in flight; retry after it completes"}
	ErrReserved error = &rpc.Error{Code: "conflict", Message: "kept relays are reserved by another delivery"}
)

var errUnread = errors.New("cannot read kept relays")

// Releasing is the feature that keeps quiet messages, for a release of all of them.
type Releasing[M any] interface {
	// Message is quiet as one message, with an ID no other release or wake gives: a wake that stopped between its two saves
	// may have queued some of quiet already, and their words then go in twice, under two IDs.
	Message(quiet []M) M
	// Record notes that quiet went in, in what the feature saves beside the queue. Withdraw undoes it.
	Record(quiet []M)
	Withdraw()
	// Released hears of quiet once that is saved.
	Released(quiet []M)
}

// Release moves everything kept for the receiver into its queue, as one message, and returns what it moved.
func (r Receiver[M]) Release(ctx context.Context, from Releasing[M]) ([]M, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.book.Load(ctx) {
		return nil, errUnread
	}
	r.book.DropExpired()
	return release(ctx, r.book, from)
}

func release[M any](ctx context.Context, b Book[M], r Releasing[M]) ([]M, error) {
	if b.Busy() {
		return nil, ErrInFlight
	}
	queue, quiet := queueOf(b), b.Quiet()
	if len(quiet) == 0 {
		return nil, nil
	}
	if b.Reserved(quiet) {
		return nil, ErrReserved
	}
	setQueue(b, append(slices.Clone(queue), r.Message(quiet)))
	b.SetQuiet(nil)
	r.Record(quiet)
	var err error
	if b.OwnRows() {
		err = b.SaveReleased(ctx, quiet)
	} else {
		err = b.Save()
	}
	if err != nil {
		setQueue(b, queue)
		b.SetQuiet(quiet)
		r.Withdraw()
		b.Reload()
		return nil, err
	}
	r.Released(quiet)
	return quiet, nil
}
