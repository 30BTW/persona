package ledger

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Visibility decisions over the items. The pure rules stay in inboxvisibility and inboxcontext; these apply them to
// the book's rows while the items' lock is held. The book names no source or flow: the one-row metadata decisions are
// record's neutral methods.

// visibilityExcludedLocked reports whether it or its configured boundary excludes it. The caller holds mu.
func (b *Book) visibilityExcludedLocked(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig) bool {
	return it.IsVisibilityExcluded(cfg)
}

// visibilityWithMembersExcludedLocked also treats a survivor as excluded when any hidden merged member is excluded.
// The caller holds mu; the visited set breaks malformed merge cycles safely.
func (b *Book) visibilityWithMembersExcludedLocked(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig) bool {
	return inboxcontext.ExcludedWithMembers(it, nil, cfg,
		func(cur *record.InboxItem) *record.InboxItem {
			if stored := b.items[cur.ID]; stored != nil {
				return stored
			}
			return cur
		},
		func(cur *record.InboxItem) bool { return cur.IsVisibilityExcluded(cfg) },
		func(cur *record.InboxItem) []assistantwire.InboxMergeRef { return cur.MergedFrom },
		func(cur *record.InboxItem) []assistantwire.InboxMergeRef { return cur.VisibilityContentRefs },
		func(ref assistantwire.InboxMergeRef) (string, string) { return ref.ID, ref.Source },
		func(id string) (*record.InboxItem, bool) { m := b.items[id]; return m, m != nil },
		func(m, parent *record.InboxItem) bool { return m.MergedInto == parent.ID })
}

// visibilityAllowedLocked reports whether it is visible to the owner or an allowed extension. providerAllowed, when set,
// also gates the item's source by provider support. The caller holds mu.
func (b *Book) visibilityAllowedLocked(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool) bool {
	if it == nil {
		return false
	}
	if stored := b.items[it.ID]; stored != nil {
		it = stored
	}
	if it.VisibilityExcluded || (providerAllowed != nil && !providerAllowed[it.Source]) {
		return false
	}
	return !b.visibilityWithMembersExcludedLocked(it, cfg)
}

// visibilityWithMembersAllowedLocked additionally requires every merged member to be allowed. The caller holds mu.
func (b *Book) visibilityWithMembersAllowedLocked(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool) bool {
	if !b.visibilityAllowedLocked(it, cfg, providerAllowed) {
		return false
	}
	if stored := b.items[it.ID]; stored != nil {
		it = stored
	}
	return inboxcontext.MembersVisible(providerAllowed, it.MergedFrom, it.VisibilityContentRefs,
		func(ref assistantwire.InboxMergeRef) (string, string) { return ref.ID, ref.Source },
		func(id string) bool {
			m := b.items[id]
			return m == nil || b.visibilityAllowedLocked(m, cfg, providerAllowed)
		})
}

// visibleIDSet returns the ids visible under the extension snapshot carried in ctx, or nil for an owner request. The
// caller holds mu.
func (b *Book) visibleIDSet(ctx context.Context) map[string]bool {
	return inboxcontext.VisibleIDSet(ctx, b.items, func(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
		return b.visibilityAllowedLocked(it, cfg, allowed)
	})
}

// VisibleGroupChats is visibleGroupChatsLocked for a caller that holds nothing. The lookup reads no item.
func (b *Book) VisibleGroupChats(cfg *assistantwire.InboxVisibilityConfig) func(string, string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.visibleGroupChatsLocked(cfg)
}

// visibleGroupChatsLocked returns a lookup of chats with at least one item and none excluded, for rule-list filtering.
// The caller holds mu.
func (b *Book) visibleGroupChatsLocked(cfg *assistantwire.InboxVisibilityConfig) func(string, string) bool {
	if cfg == nil || !cfg.DirectChats {
		return nil
	}
	return inboxcontext.VisibleGroupChats(b.items, func(it *record.InboxItem) (string, string, bool) { return it.ChatTag() },
		func(it *record.InboxItem) bool { return it.VisibilityMatches(cfg) })
}

// extRuleAllowsLocked reports whether the extension rule snapshot allows it. The caller holds mu.
func (b *Book) extRuleAllowsLocked(it *record.InboxItem) bool {
	return b.extRuleVis.Allows(func(cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
		return b.visibilityWithMembersAllowedLocked(it, cfg, allowed)
	})
}

// ruleVisibleLocked reports whether a rule of source/tag/value is visible under cfg and the extension allow set.
// The caller holds mu.
func (b *Book) ruleVisibleLocked(source, tag, value string, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
	return inboxcontext.ExtensionRuleVisible(source, tag, value, cfg, allowed, b.visibleGroupChatsLocked(cfg))
}

// ItemMembersAllowed reports whether the item and every merged member are visible under the boundary. A missing id
// is allowed so the unmerge route keeps its own not-found handling.
func (b *Book) ItemMembersAllowed(id string, cfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	return it == nil || b.visibilityWithMembersAllowedLocked(it, cfg, providerAllowed)
}

// GateItemVisible answers the extension item gate for one id: a merged-away raw item the boundary hides fails
// closed; a live shown copy is judged under the lock; an item memory no longer holds is read from the durable
// store without the lock and normalized before the final locked decision. A missing row passes as visible with
// no error so the route keeps its own not-found answer.
func (b *Book) GateItemVisible(ctx context.Context, id string, cfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool) (bool, error) {
	b.mu.Lock()
	raw := b.items[id]
	if raw != nil && raw.MergedInto != "" && !b.visibilityAllowedLocked(raw, cfg, providerAllowed) {
		b.mu.Unlock()
		return false, nil
	}
	c, ok := b.snapshotShownLocked(id)
	if ok {
		vis := b.visibilityAllowedLocked(&c, cfg, providerAllowed)
		b.mu.Unlock()
		return vis, nil
	}
	b.mu.Unlock()
	st := b.store()
	if st == nil {
		return true, nil
	}
	rows, err := st.DoneInboxItemsByID(ctx, []string{id})
	if err != nil {
		return false, err
	}
	if len(rows) == 0 {
		return true, nil
	}
	var it record.InboxItem
	if json.Unmarshal(rows[0], &it) != nil || it.ID != id {
		return true, nil
	}
	c = b.StoredShown(&it)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.visibilityAllowedLocked(&c, cfg, providerAllowed), nil
}

// AnyRelated looks at the item id and those pick accepts (nil: none), and at every item merged with one of them or
// showing its content, whichever way they point, so that no hidden member or survivor masks another. It says whether cfg
// leaves one of them out, or stops accepts one. Both only read.
func (b *Book) AnyRelated(id string, pick func(*record.InboxItem) bool, cfg *assistantwire.InboxVisibilityConfig, stops func(*record.InboxItem) bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	visited := map[string]bool{}
	walk := func(seed *record.InboxItem) bool {
		return inboxreconcile.WalkInboxMergeComponent(seed, nil, visited,
			func(it *record.InboxItem) string { return it.ID },
			func(it *record.InboxItem) (bool, []string) {
				if b.visibilityWithMembersExcludedLocked(it, cfg) || stops(it) {
					return true, nil
				}
				near := make([]string, 0, 1+len(it.MergedFrom)+len(it.VisibilityContentRefs))
				if it.MergedInto != "" {
					near = append(near, it.MergedInto)
				}
				for _, ref := range it.MergedFrom {
					near = append(near, ref.ID)
				}
				for _, ref := range it.VisibilityContentRefs {
					near = append(near, ref.ID)
				}
				return false, near
			},
			func(id string) *record.InboxItem { return b.items[id] })
	}
	if walk(b.items[id]) {
		return true
	}
	if pick != nil {
		for _, it := range b.items {
			if pick(it) && walk(it) {
				return true
			}
		}
	}
	return false
}
