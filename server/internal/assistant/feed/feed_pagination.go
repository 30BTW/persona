package feed

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// feedOpenStore reads what a bounded feed read keeps from before its window (db.FeedOpen).
type feedOpenStore interface {
	FeedOpen(context.Context, string, time.Time, time.Time, int) ([]db.FeedRow, error)
}

func inFeedWindow(it assistantwire.FeedItem, c feedwindow.Cursor, planAt *time.Time) bool {
	within := func(at *time.Time) bool { return at != nil && at.After(c.Since()) && !at.After(c.Until()) }
	return !it.At.After(c.Until()) && (it.At.After(c.Since()) ||
		it.Kind == feedPlan && within(planAt) || it.Kind == feedMessage &&
		(within(CardSentAt(it)) || within(CardChangedAt(it))))
}

// Page is a page of the conversation's feed in the window now and the clear floor (clearAt, beforeClear)
// leave. It preserves since and until across every page. The cursor advances by (at,id), never by since: old updates
// may fill an entire first page.
func (s *Component) Page(ctx context.Context, conversation string, since time.Time, cursor string, now time.Time, clearAt *time.Time, beforeClear bool) ([]assistantwire.FeedItem, string, error) {
	c, ok := feedwindow.Start(conversation, since, now, clearAt, beforeClear)
	if cursor != "" {
		var err error
		if c, err = feedwindow.Resume(cursor, conversation, clearAt, beforeClear); err != nil {
			return nil, "", err
		}
	} else if !ok {
		return []assistantwire.FeedItem{}, "", nil
	}
	var items []assistantwire.FeedItem
	if st := s.host.Store(); st != nil {
		ps, ok := st.(feedwindow.PageStore)
		if !ok {
			return nil, "", errors.New("feed pagination requires a compatible store")
		}
		afterAt, afterID := c.After()
		rows, err := ps.FeedPage(ctx, conversation, c.Since(), c.Until(), afterAt, afterID, feedPage+1)
		if err != nil {
			return nil, "", err
		}
		for _, row := range rows {
			items = append(items, feedwindow.FeedItemOfRow(row))
		}
	} else {
		items, _ = s.host.KeptFeed(conversation, Window{cursor: &c})
		feedwindow.SortItems(items)
	}
	items, next := c.Page(items, feedPage)
	return s.shown(ctx, conversation, items), next, nil
}

// shown presents a page of a paged or open-feed read. Those reads cover a clipped window or a clear floor, so the
// Inbox's send and filing facts are projected onto the response only: a read of old, cleared data must not repair
// stored rows. Full and raw reads keep their separate durable reconciliation in the root.
func (s *Component) shown(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem {
	items = PresentItems(ctx, items, s.host.PresentItem)
	items = PresentMessageCards(ctx, items, s.host.CardDoneAt)
	return s.host.ArchivedFeed(ctx, conversation, items)
}

// PresentItems is items presented through present, without the Codex terminal notices earlier hubs stored as rows
// of their own. Paged reads pass the Host's per-item projection; a full read passes the same root projection before
// its durable card reconciliation.
func PresentItems(ctx context.Context, items []assistantwire.FeedItem, present func(context.Context, assistantwire.FeedItem) assistantwire.FeedItem) []assistantwire.FeedItem {
	out := make([]assistantwire.FeedItem, 0, len(items))
	for _, item := range items {
		if !feedwindow.IsCodexRouteFeed(item.ID, item.Kind, item.Ref, item.Body) {
			out = append(out, present(ctx, item))
		}
	}
	return out
}

// OpenFeed is page with what a bounded feed read adds from before its window: the cards in (floor, before] that
// still ask something of the owner (feedwindow.Open), at most the newest feedPage, as the apps read them, all in
// (at, id) order. A card page already has (an older one changed in the window) is not repeated.
func (s *Component) OpenFeed(ctx context.Context, conversation string, before time.Time, floor *time.Time, page []assistantwire.FeedItem) ([]assistantwire.FeedItem, error) {
	var after time.Time
	if floor != nil {
		after = *floor
	}
	var items []assistantwire.FeedItem
	if st := s.host.Store(); st != nil {
		fo, ok := st.(feedOpenStore)
		if !ok {
			return page, nil
		}
		rows, err := fo.FeedOpen(ctx, conversation, after, before, feedPage)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			items = append(items, feedwindow.FeedItemOfRow(row))
		}
	} else {
		var openPlans map[string]bool
		items, openPlans = s.host.KeptFeed(conversation, Window{after: after, before: before})
		items = slices.DeleteFunc(items, func(it assistantwire.FeedItem) bool {
			_, todoOpen := s.host.Todo(it.Ref)
			return !feedwindow.Open(it.Kind, openPlans[it.Ref], todoOpen, it.Body)
		})
		feedwindow.SortItems(items)
		items = items[max(0, len(items)-feedPage):]
	}
	return feedwindow.MergeOpen(s.shown(ctx, conversation, items), page), nil
}
