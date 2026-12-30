package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/connector"
)

// DuplicateIndex says which rows of one list another row supersedes, and which row stands for them. The matching is
// source-specific and stays out of the ledger, which only asks.
type DuplicateIndex struct{ found inboxview.LarkDuplicates }

// Hidden reports whether id is superseded by another row in this projection.
func (d DuplicateIndex) Hidden(id string) bool { return d.found.Hidden(id) }

// Linked reports whether id stands for a superseded row.
func (d DuplicateIndex) Linked(id string) bool {
	_, ok := d.found.Related(id)
	return ok
}

// BuildDuplicateIndex projects the items of one list window into the deduplication index. The show predicate is the
// same done-window test the list uses, so a row outside the window never dedupes a visible one.
func BuildDuplicateIndex(items map[string]*InboxItem, all bool, cutoff time.Time, cut inboxview.DoneCut) DuplicateIndex {
	found := inboxview.FindLarkDuplicates(items, all, func(it *InboxItem) (inboxview.LarkDuplicateCandidate, bool) {
		// FindLarkDuplicates applies the source-family filter itself; here only the kind, the window and connector shape gate.
		if it.Kind != KindMention || it.Connector == nil ||
			!cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.Connector != nil, cutoff, all) {
			return inboxview.LarkDuplicateCandidate{}, false
		}
		keepOwn := it.Follow != nil ||
			it.Handling != nil || it.Agent != nil || it.Suggestion != nil || it.Parent != nil ||
			len(it.Handoffs) != 0 || len(it.MergedFrom) != 0 || it.FolderBy == PathByUser || it.TitleBy == TitleByUser
		return inboxview.NewLarkDuplicateCandidate(
			it.ID, it.Source, it.Kind, it.Title, it.Sender, it.Last, it.Preview, it.Context,
			it.UpdatedAt, it.Connector.Tags, it.Connector.CanReply,
			it.Section() == TierAction, it.DoneAt == nil, keepOwn,
		), true
	})
	return DuplicateIndex{found: found}
}

// ApplyDuplicateLink appends the surviving-row reference to the item when it is not already related.
func ApplyDuplicateLink(it *InboxItem, idx DuplicateIndex) {
	ref, ok := idx.found.Related(it.ID)
	if !ok {
		return
	}
	for _, r := range it.Related {
		if r.ID == ref.ID() {
			return
		}
	}
	it.Related = append(it.Related, InboxRelated{ID: ref.ID(), Title: ref.Title(), Source: ref.Source()})
}

// MentionCopies pairs the same latest Lark mention for forwarding. Use the chat
// tag's name because either row's display title can change after delivery.
// Filing, separate work and reply routes affect only list visibility.
func MentionCopies(items map[string]*InboxItem) map[string]string {
	found := inboxview.FindLarkDuplicates(items, true, func(it *InboxItem) (inboxview.LarkDuplicateCandidate, bool) {
		if it.Kind != KindMention || it.Connector == nil {
			return inboxview.LarkDuplicateCandidate{}, false
		}
		title := it.Title
		for _, tag := range it.Connector.Tags {
			if tag.Key == connector.TagChat {
				title = tag.Name
			}
		}
		return inboxview.NewLarkDuplicateCandidate(it.ID, it.Source, it.Kind, title, it.Sender, it.Last, it.Preview, it.Context,
			it.UpdatedAt, it.Connector.Tags, true, false, true, false), true
	})
	copies := map[string]string{}
	for id := range items {
		if cli, ok := found.Related(id); ok {
			copies[id], copies[cli.ID()] = cli.ID(), id
		}
	}
	return copies
}
