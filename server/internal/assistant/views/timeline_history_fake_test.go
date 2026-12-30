package views

import (
	"context"
	"sort"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// timelineHistoryFake is the in-memory durable history the moved timeline reader reads in component tests. It
// replaces the old test-only host overrides for timeline item reads and highlight metadata through the new
// TimelineHistory storage port. The item slice and history token are read live so tests that append turns after
// constructing the host keep seeing them.
type timelineHistoryFake struct {
	history *string
	items   *[]proto.Item
	// windowTurns caps a read to the latest this many user turns (the rotation fixture's bounded-read "most"); 0: all.
	windowTurns func() int
	// onPage records the genuine user turns one store page contained (the old stub's requested read size).
	onPage func(turns int)
	// meta answers the lightweight ConversationItemMeta query the highlight overlay uses.
	meta map[string]db.ConversationItemSummary
}

func (f *timelineHistoryFake) historyValue() string {
	if f.history != nil {
		return *f.history
	}
	return ""
}

func (f *timelineHistoryFake) itemSlice() []proto.Item {
	if f.items != nil {
		return *f.items
	}
	return nil
}

func (f *timelineHistoryFake) ConversationHistory(_ context.Context, _, _ string) (*db.ConversationHistory, error) {
	items := f.itemSlice()
	var tail int
	if n := len(items); n > 0 {
		tail = items[n-1].Seq
	}
	return &db.ConversationHistory{History: f.historyValue(), TailSeq: &tail}, nil
}

func (f *timelineHistoryFake) ConversationItems(_ context.Context, _, _, history string, from, through, limit int, newest bool) ([]logwire.Item, error) {
	if history != "" && history != f.historyValue() {
		return nil, nil
	}
	items := f.itemSlice()
	if f.windowTurns != nil {
		if window := f.windowTurns(); window > 0 {
			// Every turn is a user item followed by an assistant item in these fixtures.
			if maxItems := 2 * window; len(items) > maxItems {
				items = items[len(items)-maxItems:]
			}
		}
	}
	out := make([]logwire.Item, 0, len(items))
	for _, item := range items {
		if item.Seq > from && item.Seq <= through {
			out = append(out, logwire.Item{Item: item})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Item.Seq < out[j].Item.Seq })
	if limit > 0 && len(out) > limit {
		if newest {
			out = out[len(out)-limit:]
		} else {
			out = out[:limit]
		}
	}
	if f.onPage != nil {
		turns := countGenuineUserTurns(protoItems(out))
		f.onPage(turns)
	}
	return out, nil
}

func protoItems(rows []logwire.Item) []proto.Item {
	items := make([]proto.Item, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.Item)
	}
	return items
}

func (f *timelineHistoryFake) ConversationItem(_ context.Context, _, _, history, itemID string) (*logwire.Item, error) {
	if history != "" && history != f.historyValue() {
		return nil, nil
	}
	for _, item := range f.itemSlice() {
		if item.ID == itemID {
			row := logwire.Item{Item: item}
			return &row, nil
		}
	}
	return nil, nil
}

func (f *timelineHistoryFake) ConversationItemMeta(_ context.Context, _, _, _ string, _ []string) (map[string]db.ConversationItemSummary, error) {
	return f.meta, nil
}

var _ TimelineHistoryStore = (*timelineHistoryFake)(nil)
