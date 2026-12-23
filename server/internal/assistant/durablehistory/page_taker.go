package durablehistory

import (
	"context"
	"encoding/json"
)

type pageTakerKey struct{}

// takenPage is Answer's result for a page it handed to the caller's taker.
var takenPage = json.RawMessage("null")

// WithPageTaker lets the caller of Answer in this process take a session.items page as Answer built it: without it the
// page is encoded here only for the caller to decode it again. take runs at most once, before Answer returns, and only
// for a page; Answer then returns no body for it. Every other answer, an error included, comes back as before. The
// page's items share their content with other readers of the same source page, so the caller copies an item before it
// changes one and never writes through an item's pointers.
func WithPageTaker(ctx context.Context, take func(Page)) context.Context {
	return context.WithValue(ctx, pageTakerKey{}, take)
}

// pageTaker is the taker ctx carries and ctx without it, so that a read made to build the answer cannot reach it.
func pageTaker(ctx context.Context) (func(Page), context.Context) {
	take, _ := ctx.Value(pageTakerKey{}).(func(Page))
	if take == nil {
		return nil, ctx
	}
	return take, context.WithValue(ctx, pageTakerKey{}, nil)
}

// answerPage hands page to take, or encodes it for a caller without one.
func answerPage(take func(Page), page Page) (json.RawMessage, error) {
	if take != nil {
		take(page)
		return takenPage, nil
	}
	return json.Marshal(page)
}
