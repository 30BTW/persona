package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// inboxListMemoOn: off, GET /api/v1/inbox encodes every item again, as before the memo.
const inboxListMemoOn = true

// inboxMemoVerify is set by the package's tests (TestMain): every list also encodes each kept item again and notes a
// difference (inboxMemoStale), so a change of an item that forgets nothing (touched, chainAdd, saveInboxPrepared)
// fails the run.
var inboxMemoVerify bool

// inboxListMemo wraps inboxview.ListMemo[InboxItem] under inboxBook.mu and retains forget(id)
// for frozen callers inside the assistant package.
type inboxListMemo struct {
	inboxview.ListMemo[InboxItem]
}

func (m *inboxListMemo) forget(id string) {
	m.Forget(id)
}

// leanListed is a listed copy as a list asked with chain=last lists it (#4742): a done item keeps its newest chain
// entry and says how many it has. nil when the copy is listed the same either way.
func leanListed(c *InboxItem) *InboxItem {
	chain, count, ok := inboxview.LeanChain(c.DoneAt != nil, c.Chain)
	if !ok {
		return nil
	}
	l := *c
	l.Chain, l.ChainCount = chain, count
	return &l
}

// forgetListed drops the kept bytes of the items changed, under b.mu.
func (b *inboxBook) forgetListed(changed []*InboxItem) {
	for _, it := range changed {
		b.listMemo.forget(it.ID)
	}
}

// inboxListRaw is inboxListAt as GET /api/v1/inbox writes it: each item's JSON, newest first, and as_of. Only the
// items without kept bytes are copied (under b.mu) and encoded (after it). False when an item cannot be encoded.
func (s *Service) inboxListRaw(all bool) ([][]byte, time.Time, bool) {
	out, _, now, ok := s.inboxListBytes(inboxShape{all: all}, false, nil)
	return out, now, ok
}

// inboxListBytes returns the base JSON. Projection inputs, when requested, are captured under the same lock.
func (s *Service) inboxListBytes(shape inboxShape, withIDs bool, hints *inboxview.Hints) ([][]byte, []string, time.Time, bool) {
	all := shape.all
	b := &s.inbox
	m := &b.listMemo
	b.mu.Lock()
	now := time.Now()
	shape.read.Acquired(now)
	cutoff := now.Add(-inboxKeepDone)
	var verify func(*InboxItem, []byte, []byte)
	if inboxMemoVerify {
		verify = verifyListed
	}
	if verify != nil && shape.read != nil {
		m.VerifyKept(b.items, verify)
	}
	if raw, ids, hit := m.LookupList(shape.read, shape.view(), len(b.items), cutoff, hints); hit {
		b.mu.Unlock()
		shape.read.Released()
		return raw, ids, now, true
	}
	var cut inboxview.DoneCut
	var duplicates inboxview.LarkDuplicates
	items := inboxview.SingleEdit(shape.read, b.items, func(it *InboxItem) (string, bool) {
		return it.Source, it.DoneAt == nil && inboxShows(it, cutoff, cut, all) && (!shape.omitFolded || it.KeepWithoutFoldedNoise())
	}, func(it *InboxItem) time.Time { return it.UpdatedAt })
	if items == nil {
		items = b.items
		cut = b.listedDoneCut(cutoff, all)
		duplicates = b.larkDuplicates(cutoff, cut, all)
	}
	visible := func(it *InboxItem) bool { return !duplicates.Hidden(it.ID) && inboxShows(it, cutoff, cut, all) }
	items = inboxview.SelectInitial(shape.read, items, visible, func(it *InboxItem) (time.Time, bool) { return it.UpdatedAt, it.Section() == StatusAction })
	batch := m.BeginBatch(len(b.items), len(items), shape.lean)
	var hitVerify func(*InboxItem, []byte, []byte)
	if verify != nil && shape.read == nil {
		hitVerify = verify
	}
	for _, it := range items {
		shape.read.Observe(it.ID, it.Source, it.DoneAt)
		if !visible(it) {
			continue
		}
		it.Arrived(now)
		if shape.omitFolded && !it.KeepWithoutFoldedNoise() {
			continue
		}
		if shape.owner {
			hints.Capture(it.ID, inboxViewItem(it))
		}
		if _, linked := duplicates.Related(it.ID); linked {
			// This copy depends on another row. Keep the ordinary memo item-local.
			c := it.Listed()
			linkLarkDuplicate(duplicates, &c)
			batch.AddUncached(it.ID, it.UpdatedAt, &c)
		} else {
			m.Reserve(batch, it.ID, it, it.UpdatedAt, (*InboxItem).Listed, hitVerify)
		}
	}
	m.Sweep(b.items)
	b.mu.Unlock()
	shape.read.Released()
	withIDs = withIDs || shape.owner && len(*hints) > 0
	ids, out, encoded, ok := batch.Encode(withIDs, shape.read, hints, leanListed)
	if !ok {
		return nil, nil, now, false
	}
	if batch.NeedsCommit(shape.read) {
		b.mu.Lock()
		m.Commit(encoded, batch.Misses(), shape.read, ids, out, hints)
		b.mu.Unlock()
	}
	return out, ids, now, true
}

// inboxListResponse is GET /api/v1/inbox's typed answer when the item memo is off. stored_sources is unknown when the
// store could not supply it; an older client ignores it either way.
type inboxListResponse struct {
	AsOf          time.Time                         `json:"as_of"`
	Items         []InboxItem                       `json:"items"`
	StoredSources *assistantwire.InboxStoredSources `json:"stored_sources,omitempty"`
	Triage        InboxTriage                       `json:"triage"`
	AIVisible     bool                              `json:"ai_visible,omitempty"`
}

// writeInboxList writes GET /api/v1/inbox's answer for all (and POST /api/v1/inbox/refresh's): the bytes
// apierr.WriteJSON writes of inboxListResponse, its keys in declaration order, HTML escaped as encoding/json escapes
// them and a newline at the end, with each item's kept bytes in place.
func (s *Service) writeInboxList(w http.ResponseWriter, r *http.Request, all, omitFolded bool) {
	presence := s.inboxPresence(r)
	r, collected := inboxview.StartList(r)
	if inboxListMemoOn {
		var hints inboxview.Hints
		owner := fullRole(r)
		shape := inboxShape{all: all, owner: owner, omitFolded: omitFolded}
		items, ids, asOf, ok := s.inboxListBytes(shape, owner && s.inboxTodoLinkReader() != nil, &hints)
		collected(len(items))
		if ok {
			if !s.projectInboxBytes(w, r, ids, hints, items) || inboxview.WriteList(w, items, asOf, s.inboxTriageJSON(), presence) {
				return
			}
		}
	}
	var keep func(*InboxItem) bool
	if omitFolded {
		keep = (*InboxItem).KeepWithoutFoldedNoise
	}
	items, asOf := s.inboxListWhere(all, keep)
	if s.projectInboxItems(w, r, items) {
		apierr.WriteJSON(w, inboxListResponse{AsOf: asOf, Items: items, StoredSources: presence, Triage: s.inboxTriage()})
	}
}

func (s *Service) inboxTriageJSON() json.RawMessage {
	raw, _ := json.Marshal(s.inboxTriage()) // Triage contains only strings and counts.
	return raw
}

func (s *Service) projectInboxBytes(w http.ResponseWriter, r *http.Request, ids []string, hints inboxview.Hints, raws [][]byte) bool {
	if len(ids) == 0 || !fullRole(r) {
		return true
	}
	projected, ok := s.readInboxProjection(w, r, ids, hints)
	inboxview.AppendProjections(raws, ids, projected)
	return ok
}

// Tests check memoized rows against fresh encodings even when the whole list hits.
var inboxMemoStale inboxview.Verification

func verifyListed(it *InboxItem, kept, keptLean []byte) {
	inboxview.VerifyListed(&inboxMemoStale, it.ID, kept, keptLean, it.Listed(), leanListed)
}

// larkDuplicates projects a single Inbox row for an unambiguous latest mention under b.mu.
func (b *inboxBook) larkDuplicates(cutoff time.Time, cut inboxview.DoneCut, all bool) inboxview.LarkDuplicates {
	return inboxview.FindLarkDuplicates(b.items, all, func(it *InboxItem) (inboxview.LarkDuplicateCandidate, bool) {
		if (it.Source != "larkcli" && it.Source != "larkx") || it.Connector == nil || !inboxShows(it, cutoff, cut, all) {
			return inboxview.LarkDuplicateCandidate{}, false
		}
		keepOwn := it.Follow != nil ||
			it.Handling != nil || it.Agent != nil || it.Suggestion != nil || it.Parent != nil ||
			len(it.Handoffs) != 0 || len(it.MergedFrom) != 0 || it.FolderBy == FolderByUser || it.TitleBy == TitleByUser
		return inboxview.NewLarkDuplicateCandidate(
			it.ID, it.Source, it.Kind, it.Title, it.Sender, it.Last, it.Preview, it.Context,
			it.UpdatedAt, it.Connector.Tags, it.Connector.CanReply,
			it.Section() == StatusAction, it.DoneAt == nil, keepOwn,
		), true
	})
}

func linkLarkDuplicate(d inboxview.LarkDuplicates, it *InboxItem) {
	ref, ok := d.Related(it.ID)
	if ok && !slices.ContainsFunc(it.Related, func(r InboxRelated) bool { return r.ID == ref.ID() }) {
		it.Related = append(it.Related, InboxRelated{ID: ref.ID(), Title: ref.Title(), Source: ref.Source()})
	}
}

// listedDoneCut is where a list of all (connectors' items too) or not cuts the done items within cutoff. Under b.mu.
func (b *inboxBook) listedDoneCut(cutoff time.Time, all bool) inboxview.DoneCut {
	return inboxview.ComputeDoneCut(b.items, cutoff, all, inboxListDone, func(it *InboxItem) (string, *time.Time, bool) {
		return it.ID, it.DoneAt, it.Connector != nil
	})
}

// inboxShows says whether a list of all (or not) made with cutoff and cut shows the item.
func inboxShows(it *InboxItem, cutoff time.Time, cut inboxview.DoneCut, all bool) bool {
	return cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.Connector != nil, cutoff, all)
}
