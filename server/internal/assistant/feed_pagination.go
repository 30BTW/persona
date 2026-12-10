package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/db"
)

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
	now    time.Time
	before bool
}

type feedClearWindowKey struct{}

func (s *Service) feedClearWindow(ctx context.Context, conversation string, before bool, now time.Time) (feedClearWindow, error) {
	window := feedClearWindow{now: now}
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return window, nil
	}
	c, err := st.LogicalConversation(ctx, s.settings(ctx).MachineID, conversation)
	if err == nil && c != nil && c.ClearFloorAt != nil {
		window.at, window.before = c.ClearFloorAt, before
	}
	return window, err
}

// pagedFeed preserves since and until across every page. The cursor advances by
// (at,id), never by since: old updates may fill an entire first page.
func (s *Service) pagedFeed(ctx context.Context, conversation string, since time.Time, cursor string) ([]FeedItem, string, error) {
	window, ok := ctx.Value(feedClearWindowKey{}).(feedClearWindow)
	if !ok {
		window.now = decisionNow()
	}
	c, ok := feedwindow.Start(conversation, since, window.now, window.at, window.before)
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
			items = append(items, FeedItem(row))
		}
	} else {
		s.tasks.mu.Lock()
		for _, it := range s.tasks.feed[conversation] {
			if c.Follows(it.At, it.ID) && inFeedWindow(it, c, s.tasks.plans[it.Ref]) {
				items = append(items, it)
			}
		}
		s.tasks.mu.Unlock()
		feedwindow.SortItems(items)
	}
	items, next := c.Page(items, feedPage)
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
			items = append(items, FeedItem(row))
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
		feedwindow.SortItems(items)
		items = items[max(0, len(items)-feedPage):]
	}
	return feedwindow.MergeOpen(s.shownFeed(ctx, conversation, items), page), nil
}

// shownFeed is items as the apps read them: task notices and plan snapshots worked out, message cards settled and
// filed, archived cards left out.
func (s *Service) shownFeed(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	for i, item := range items {
		items[i] = s.presentFeedItem(ctx, readTaskNotice(item), nil)
	}
	s.settleCards(ctx, items)
	s.fileCards(ctx, items)
	return s.logicalHistory().FilterArchivedFeed(ctx, conversation, items)
}
