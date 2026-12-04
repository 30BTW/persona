package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/db"
)

// feedPageStore is optional so legacy Store implementations retain their original
// Feed behavior. Explicit pagination needs a store with this bounded query.
type feedPageStore interface {
	FeedPage(context.Context, string, time.Time, time.Time, time.Time, string, int) ([]db.FeedRow, error)
}

// feedOpenStore reads what a bounded feed read keeps from before its window (db.FeedOpen).
type feedOpenStore interface {
	FeedOpen(context.Context, string, time.Time, time.Time, int) ([]db.FeedRow, error)
}

func inFeedWindow(it FeedItem, c feedwindow.Cursor, plan *TaskPlan) bool {
	within := func(at *time.Time) bool { return at != nil && at.After(c.Since()) && !at.After(c.Until()) }
	return !it.At.After(c.Until()) && (it.At.After(c.Since()) ||
		it.Kind == feedPlan && plan != nil && within(&plan.UpdatedAt) || it.Kind == feedMessage &&
		(within(cardSentAt(it)) || within(cardChangedAt(it))))
}

type feedClearWindow struct {
	at     *time.Time
	before bool
}

type feedClearWindowKey struct{}

func (s *Service) feedClearWindow(ctx context.Context, conversation string, before bool) (feedClearWindow, error) {
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return feedClearWindow{}, nil
	}
	c, err := st.LogicalConversation(ctx, s.settings(ctx).MachineID, conversation)
	if err != nil || c == nil || c.ClearFloorAt == nil {
		return feedClearWindow{}, err
	}
	return feedClearWindow{at: c.ClearFloorAt, before: before}, nil
}

// pagedFeed preserves since and until across every page. The cursor advances by
// (at,id), never by since: old updates may fill an entire first page.
func (s *Service) pagedFeed(ctx context.Context, conversation string, since time.Time, cursor string) ([]FeedItem, string, error) {
	window, _ := ctx.Value(feedClearWindowKey{}).(feedClearWindow)
	c, ok := feedwindow.Start(conversation, since, decisionNow(), window.at, window.before)
	if cursor != "" {
		var err error
		if c, err = feedwindow.Resume(cursor, conversation, window.at, window.before); err != nil {
			return nil, "", err
		}
	} else if !ok {
		return []FeedItem{}, "", nil
	}
	var items []FeedItem
	if st := s.store(); st != nil {
		ps, ok := st.(feedPageStore)
		if !ok {
			return nil, "", errors.New("feed pagination requires a compatible store")
		}
		afterAt, afterID := c.After()
		rows, err := ps.FeedPage(ctx, conversation, c.Since(), c.Until(), afterAt, afterID, feedPage+1)
		if err != nil {
			return nil, "", err
		}
		for _, row := range rows {
			items = append(items, FeedItem{ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Ref: row.Ref, Body: row.Body})
		}
	} else {
		s.tasks.mu.Lock()
		for _, it := range s.tasks.feed[conversation] {
			if c.Follows(it.At, it.ID) && inFeedWindow(it, c, s.tasks.plans[it.Ref]) {
				items = append(items, it)
			}
		}
		s.tasks.mu.Unlock()
		slices.SortFunc(items, func(a, b FeedItem) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	}
	next := ""
	if len(items) > feedPage {
		items = items[:feedPage]
		last := items[len(items)-1]
		next = c.Next(last.At, last.ID)
	}
	return s.shownFeed(ctx, conversation, items), next, nil
}

// openFeed is page with what a bounded feed read adds from before its window: the cards in (floor, before] that
// still ask something of the owner (feedwindow.Open), at most the newest feedPage, as the apps read them, all in
// (at, id) order. A card page already has (an older one changed in the window) is not repeated.
func (s *Service) openFeed(ctx context.Context, conversation string, before time.Time, floor *time.Time, page []FeedItem) ([]FeedItem, error) {
	var after time.Time
	if floor != nil {
		after = *floor
	}
	var items []FeedItem
	if st := s.store(); st != nil {
		fo, ok := st.(feedOpenStore)
		if !ok {
			return page, nil
		}
		rows, err := fo.FeedOpen(ctx, conversation, after, before, feedPage)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			items = append(items, FeedItem{ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Ref: row.Ref, Body: row.Body})
		}
	} else {
		openPlans := map[string]bool{}
		s.tasks.mu.Lock()
		for _, it := range s.tasks.feed[conversation] {
			if it.At.After(after) && !it.At.After(before) {
				items = append(items, it)
				openPlans[it.Ref] = s.tasks.plans[it.Ref] != nil && s.tasks.plans[it.Ref].State == planOpen
			}
		}
		s.tasks.mu.Unlock()
		items = slices.DeleteFunc(items, func(it FeedItem) bool {
			todo, ok := s.todoNow(it.Ref)
			return !feedwindow.Open(it.Kind, openPlans[it.Ref], ok && todo.DoneAt == nil, it.Body)
		})
		slices.SortFunc(items, func(a, b FeedItem) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
		items = items[max(0, len(items)-feedPage):]
	}
	items = slices.DeleteFunc(s.shownFeed(ctx, conversation, items), func(it FeedItem) bool {
		return it.Kind == feedMessage && !feedwindow.Unanswered(it.Body) || slices.ContainsFunc(page, func(p FeedItem) bool { return p.ID == it.ID })
	})
	items = append(items, page...)
	slices.SortStableFunc(items, func(a, b FeedItem) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	return items, nil
}

// shownFeed is items as the apps read them: task notices and plan snapshots worked out, message cards settled and
// filed, archived cards left out.
func (s *Service) shownFeed(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	for i, item := range items {
		items[i] = s.presentFeedItem(ctx, readTaskNotice(item), nil)
	}
	s.settleCards(ctx, items)
	s.fileCards(ctx, items)
	return s.filterArchivedFeed(ctx, conversation, items)
}
