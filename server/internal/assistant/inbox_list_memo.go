package assistant

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// GET /api/v1/inbox keeps each listed item's JSON and writes the answer from those bytes. It used to copy every item
// (listed) and encode all of them again on every GET: about 3.8 ms and 1.9 MB at 400 items, the manager's largest
// share of an inbox push, which every app answers with a GET.
//
// listed depends on the item alone (no clock, no request, no setting), so an item's bytes stay right until the item
// changes. A change the rollback bookkeeping stamps (touched: settle, a filing, a parent link) forgets the item's
// bytes at once; every change is saved through saveInboxPrepared, which forgets them as it starts (before it waits for
// another save), as it takes the rows and after its finish (a failed row's undo). Saved is not soon enough for a
// change that makes a call before its save (a reply, a hand-off's Agent, a group append, an event's conversation
// being started) or is never saved itself (a reply kept open by a move meanwhile): those forget as they change the
// item, in chainAdd (every chain entry), putEvent and startInboxAgents. An item replaced under its id (loadInbox,
// admission, the history, grouping) is told apart by its pointer, a dropped one by drop and the sweep below. Tests
// check every kept item against a fresh encoding on every list (inboxMemoVerify).

// inboxListMemoOn: off, GET /api/v1/inbox encodes every item again, as before the memo.
const inboxListMemoOn = true

// inboxMemoVerify is set by the package's tests (TestMain): every list also encodes each kept item again and notes a
// difference (inboxMemoStale), so a change of an item that forgets nothing (touched, chainAdd, saveInboxPrepared)
// fails the run.
var inboxMemoVerify bool

// inboxListMemo is the items' kept bytes, under inboxBook.mu.
type inboxListMemo struct {
	kept    map[string]inboxListed
	tok     uint64 // the last token handed to an encoding in flight
	encoded int    // items encoded for a GET so far (tests)
}

// inboxListed is one item's bytes as listed, for that item (pointer): nil raw is an encoding in flight, stored only by
// the GET holding tok, and only while nothing forgot it meanwhile. lean is the item as a list asked with chain=last
// lists it (leanListed): the same slice as raw unless the item is done with more than one chain entry.
type inboxListed struct {
	it   *InboxItem
	raw  []byte
	lean []byte
	tok  uint64
}

// leanListed is a listed copy as a list asked with chain=last lists it (#4742): a done item keeps its newest chain
// entry and says how many it has. Nearly every listed item is a done one, kept for undo; their chains were about half
// of a busy hub's list (1.7 of 3.5 MB), and an app draws one only when the item is opened, where it reads the item
// itself. nil when the copy is listed the same either way.
func leanListed(c *InboxItem) *InboxItem {
	if c.DoneAt == nil || len(c.Chain) < 2 {
		return nil
	}
	l := *c
	l.Chain, l.ChainCount = c.Chain[len(c.Chain)-1:], len(c.Chain)
	return &l
}

// keepWithoutFoldedNoise keeps handoffs so conversations can show their wrap-up chips.
func (it *InboxItem) keepWithoutFoldedNoise() bool {
	return len(it.Handoffs) > 0 || it.status() != StatusNoise || it.nowKey() != NowFolded
}

// forgetListed drops the kept bytes of the items changed, under b.mu.
func (b *inboxBook) forgetListed(changed []*InboxItem) {
	for _, it := range changed {
		delete(b.listMemo.kept, it.ID)
	}
}

// inboxListRow is one listed item of a GET: its bytes, or the copy to encode once b.mu is let go.
type inboxListRow struct {
	it  *InboxItem
	at  time.Time
	raw []byte
	c   *InboxItem
	tok uint64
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
	cut := b.listedDoneCut(cutoff, all)
	duplicates := b.larkDuplicates(cutoff, cut, all)
	if m.kept == nil {
		m.kept = make(map[string]inboxListed, len(b.items))
	}
	visible := func(it *InboxItem) bool { return !duplicates.hidden[it.ID] && inboxShows(it, cutoff, cut, all) }
	items := inboxview.SelectInitial(shape.read, b.items, visible, func(it *InboxItem) (time.Time, bool) { return it.UpdatedAt, it.status() == StatusAction })
	rows := make([]inboxListRow, 0, len(items))
	misses := 0
	for _, it := range items {
		if !visible(it) {
			continue
		}
		it.arrived(now)
		if shape.omitFolded && !it.keepWithoutFoldedNoise() {
			continue
		}
		row := inboxListRow{it: it, at: it.UpdatedAt}
		if shape.owner {
			hints.Capture(it.ID, inboxViewItem(it))
		}
		if _, linked := duplicates.related[it.ID]; linked {
			// This copy depends on another row. Keep the ordinary memo item-local.
			c := it.listed()
			duplicates.link(&c)
			row.c = &c
		} else if e := m.kept[it.ID]; e.it == it && e.raw != nil {
			row.raw = e.raw
			if shape.lean {
				row.raw = e.lean
			}
			if inboxMemoVerify {
				verifyListed(it, e.raw, e.lean)
			}
		} else {
			c := it.listed()
			m.tok++
			row.c, row.tok = &c, m.tok
			m.kept[it.ID] = inboxListed{it: it, tok: m.tok}
			misses++
		}
		rows = append(rows, row)
	}
	if len(m.kept) > len(b.items) { // items gone some other way than drop (a new item's row undone)
		for id, e := range m.kept {
			if b.items[id] != e.it {
				delete(m.kept, id)
			}
		}
	}
	b.mu.Unlock()
	shape.read.Released()
	slices.SortFunc(rows, func(x, y inboxListRow) int { return inboxview.CompareListRows(x.at, x.it.ID, y.at, y.it.ID) })
	out := make([][]byte, len(rows))
	var encoded []inboxListed // the misses' bytes, both shapes, to keep (tok is the row's)
	if misses > 0 {
		encoded = make([]inboxListed, 0, misses)
	}
	var ids []string
	withIDs = withIDs || shape.owner && len(*hints) > 0
	if withIDs {
		ids = make([]string, len(rows))
	}
	for i := range rows {
		if withIDs {
			ids[i] = rows[i].it.ID
		}
		if rows[i].c != nil {
			raw, err := json.Marshal(rows[i].c) // by pointer, as an element of the []InboxItem it was encoded in
			if err != nil {
				return nil, nil, now, false
			}
			lean := raw
			if l := leanListed(rows[i].c); l != nil {
				if lean, err = json.Marshal(l); err != nil {
					return nil, nil, now, false
				}
			}
			if rows[i].tok != 0 {
				encoded = append(encoded, inboxListed{it: rows[i].it, raw: raw, lean: lean, tok: rows[i].tok})
			}
			rows[i].raw = raw
			if shape.lean {
				rows[i].raw = lean
			}
		}
		out[i] = rows[i].raw
	}
	if misses > 0 {
		b.mu.Lock()
		for _, r := range encoded {
			if e, ok := m.kept[r.it.ID]; ok && e.raw == nil && e.tok == r.tok {
				m.kept[r.it.ID] = inboxListed{it: r.it, raw: r.raw, lean: r.lean}
			}
		}
		m.encoded += misses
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
}

// writeInboxList writes GET /api/v1/inbox's answer for all (and POST /api/v1/inbox/refresh's): the bytes
// apierr.WriteJSON writes of inboxListResponse, its keys in declaration order, HTML escaped as encoding/json escapes
// them and a newline at the end, with each item's kept bytes in place.
func (s *Service) writeInboxList(w http.ResponseWriter, r *http.Request, all, omitFolded bool) {
	stored, known := s.inboxStoredSources(r.Context())
	var presence *assistantwire.InboxStoredSources
	if known {
		presence = &stored
	}
	if inboxListMemoOn {
		var hints inboxview.Hints
		owner := fullRole(r)
		shape := inboxShape{all: all, owner: owner, omitFolded: omitFolded}
		if items, ids, asOf, ok := s.inboxListBytes(shape, owner && s.inboxTodoLinkReader() != nil, &hints); ok {
			if !s.projectInboxBytes(w, r, ids, hints, items) || inboxview.WriteList(w, items, asOf, s.inboxTriageJSON(), presence) {
				return
			}
		}
	}
	var keep func(*InboxItem) bool
	if omitFolded {
		keep = (*InboxItem).keepWithoutFoldedNoise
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

// verifyListed (tests) notes an item whose kept bytes, either of them, are not its encoding now. Under b.mu.
func verifyListed(it *InboxItem, kept, keptLean []byte) {
	c := it.listed()
	lean := &c
	if l := leanListed(&c); l != nil {
		lean = l
	}
	for _, v := range []struct {
		kept []byte
		c    *InboxItem
	}{{kept, &c}, {keptLean, lean}} {
		if fresh, err := json.Marshal(v.c); err == nil && !bytes.Equal(fresh, v.kept) {
			inboxMemoStale.note(fmt.Sprintf("inbox item %s listed from stale bytes\nkept:  %s\nfresh: %s\n%s", it.ID, v.kept, fresh, debug.Stack()))
		}
	}
}

// inboxMemoStale is what verifyListed found.
var inboxMemoStale staleNotes

type staleNotes struct {
	mu    sync.Mutex
	notes []string
}

func (n *staleNotes) note(s string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.notes) < 20 {
		n.notes = append(n.notes, s)
	}
}

func (n *staleNotes) taken() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.notes
	n.notes = nil
	return out
}
