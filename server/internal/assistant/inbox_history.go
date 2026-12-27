package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The done items' history (GET /api/v1/inbox/done, #2200): the list shows the newest ledger.ListDone of the items done
// within ledger.KeepDone (inbox_list_done.go) and the manager holds them for ledger.ForgetAfter, but the database keeps them for ledger.KeepHistory; this pages them, newest done first. A
// manager without a database pages the done items it holds. The pages are one manager's: the hub stamps the items
// with it but does not merge managers (each one's cursor is its own), the apps ask each manager and merge.
//
// An item of the history memory no longer holds still opens (GET /api/v1/inbox/{id} reads its row, storedInboxItem)
// and can be brought back (a reopen loads its row first, restoreInbox); filing it again finds no item, as before.

const (
	inboxHistoryLimit = 50  // items in a page when the request names no limit
	inboxHistoryMax   = 200 // the most a page holds
)

var (
	errInboxHistoryLimit  = i18n.ErrEnglish("inbox-errors.history_limit", i18n.Args{"max": inboxHistoryMax})
	errInboxHistoryCursor = i18n.ErrEnglish("inbox-errors.history_cursor")
	errInboxHistoryZone   = i18n.ErrEnglish("inbox-errors.history_zone")
)

// inboxHistoryCursor is where the next page starts: the last item's done_at (RFC 3339) and id.
type inboxHistoryCursor struct {
	Before   string `json:"before"`
	BeforeID string `json:"before_id"`
}

// inboxHistoryPage is GET /api/v1/inbox/done's answer: next only when the page is full (the one after may still be
// empty). Truncated is true only when an extension scan hit the page scan cap before exhausting history.
type inboxHistoryPage struct {
	Items     []InboxItem         `json:"items"`
	Next      *inboxHistoryCursor `json:"next,omitempty"`
	Truncated bool                `json:"truncated,omitempty"`
}

func (s *Service) inboxHistoryRoutes() {
	// ?before=<done_at>&before_id=<id> (a page's next; none: from the newest), ?limit= (1 to inboxHistoryMax), and
	// ?sources=all for the connectors' items, as GET /api/v1/inbox.
	s.handle("GET /api/v1/inbox/done", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxDone(inboxVisGate(s), w, r, inboxHistoryQuery, s.inboxHistory,
			func(w http.ResponseWriter, r *http.Request, p inboxHistoryPage) bool {
				return s.projectInboxItems(w, r, p.Items)
			},
			func(err error) { s.logf("inbox: history: %v", err) })
	})
	// ?tz=<IANA zone> (required) and ?sources=all, as above: how many items each calendar day of the history has
	// there, so the apps' Done shows every day's count and jumps to one with ?before= (#2967).
	s.handle("GET /api/v1/inbox/done/days", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxDoneDays(inboxVisGate(s), w, r, s.inboxDoneDays,
			func(tz string, days []db.InboxDay, truncated bool) any {
				return inboxDoneDays{TZ: tz, Days: days, Truncated: truncated}
			},
			func(err error) { s.logf("inbox: history days: %v", err) }, errInboxHistoryZone)
	})
}

// inboxDoneDays is GET /api/v1/inbox/done/days' answer: the zone it counted in and the days, newest first.
type inboxDoneDays struct {
	TZ        string        `json:"tz"`
	Days      []db.InboxDay `json:"days"`
	Truncated bool          `json:"truncated,omitempty"`
}

func makeInboxDay(day string, count int) db.InboxDay { return db.InboxDay{Day: day, Count: count} }

// inboxDoneDays counts the done items per calendar day in loc (named tz): the database's, or the ones memory holds
// when there is none, as the history's pages are.
func (s *Service) inboxDoneDays(
	ctx context.Context, tz string, loc *time.Location, connectors, extVis bool,
	visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) ([]db.InboxDay, bool, error) {
	if st := s.inboxDB(); st != nil {
		return inboxcontext.LoadDoneDays(extVis, loc,
			func() ([]db.InboxDay, error) { return st.DoneInboxDays(ctx, tz, connectors) },
			doneBatchLoader(s, ctx, st, db.InboxDoneQuery{Connectors: connectors}, true, visCfg, allowed),
			func(it *InboxItem) *time.Time { return it.DoneAt }, makeInboxDay)
	}
	b := &s.inbox
	b.Hold()
	defer b.Release()
	return b.doneDaysFiltered(loc, connectors, extVis, visCfg, allowed), false, nil
}

// doneDays counts the done items memory holds per calendar day in loc, newest day first, as the database counts them
// (DoneInboxDays). Under b.mu.
func (b *inboxBook) doneDays(loc *time.Location, connectors bool) []db.InboxDay {
	return b.doneDaysFiltered(loc, connectors, false, nil, nil)
}

func (b *inboxBook) doneDaysFiltered(
	loc *time.Location, connectors, extVis bool,
	visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) []db.InboxDay {
	return inboxcontext.CollectDoneTimes(b.Held().Items(), loc, func(it *InboxItem) (*time.Time, bool) {
		ok := it.DoneAt != nil && (connectors || it.Connector == nil) && (!extVis || inboxVisibilityAllowedLocked(b, it, visCfg, allowed))
		return it.DoneAt, ok
	}, makeInboxDay)
}

// inboxHistoryQuery reads a history request's page.
func inboxHistoryQuery(v url.Values) (db.InboxDoneQuery, error) {
	filter, err := inboxSourceFilter(v)
	q := db.InboxDoneQuery{
		Limit:             inboxHistoryLimit,
		Connectors:        v.Get("sources") == "all" || filter != (db.InboxSourceFilter{}),
		InboxSourceFilter: filter,
	}
	if err != nil {
		return q, err
	}
	q.Limit, q.Before, q.BeforeID, err = inboxcontext.ParseDoneQuery(
		v, inboxHistoryLimit, inboxHistoryMax, errInboxHistoryLimit, errInboxHistoryCursor,
	)
	return q, err
}

func doneBatchLoader(
	s *Service, ctx context.Context, st ledger.Rows, base db.InboxDoneQuery, extVis bool,
	visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) func(time.Time, string, int) ([]InboxItem, time.Time, string, int, error) {
	return func(before time.Time, beforeID string, fetchLimit int) ([]InboxItem, time.Time, string, int, error) {
		q := base
		q.Before, q.BeforeID, q.Limit = before, beforeID, fetchLimit
		rows, err := st.DoneInboxItems(ctx, q)
		if err != nil {
			return nil, time.Time{}, "", 0, err
		}
		b := &s.inbox
		b.Hold()
		kept, lastAt, lastID := inboxcontext.DecodeDoneBatch(rows,
			func(r db.InboxRow) ([]byte, string, *time.Time) { return r.Data, r.ID, r.DoneAt },
			func(raw []byte) (InboxItem, bool) {
				var it InboxItem
				if json.Unmarshal(raw, &it) != nil || it.ID == "" {
					return InboxItem{}, false
				}
				b.Stored(&it)
				if extVis && !inboxVisibilityAllowedLocked(b, &it, visCfg, allowed) {
					return InboxItem{}, false
				}
				return it.Listed(), true
			})
		b.Release()
		return kept, lastAt, lastID, len(rows), nil
	}
}

// inboxHistory is one page of the done items: the database's, or the ones memory holds when there is none.
func (s *Service) inboxHistory(
	ctx context.Context, q db.InboxDoneQuery, extVis bool,
	visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) (inboxHistoryPage, error) {
	b, st := &s.inbox, s.inboxDB()
	items, next, truncated, err := inboxcontext.BuildDonePage(
		st != nil, q.Limit, q.Before, q.BeforeID, extVis,
		func() []InboxItem {
			b.Hold()
			defer b.Release()
			done := b.doneItemsFiltered(q, extVis, visCfg, allowed)
			out := make([]InboxItem, 0, len(done))
			for _, it := range done {
				out = append(out, it.Listed())
			}
			return out
		},
		doneBatchLoader(s, ctx, st, q, extVis, visCfg, allowed),
		func(it *InboxItem) (time.Time, string) {
			if it.DoneAt == nil {
				return time.Time{}, it.ID
			}
			return *it.DoneAt, it.ID
		},
		historyCursor,
	)
	return inboxHistoryPage{Items: items, Next: next, Truncated: truncated}, err
}

// doneItems is q's page of the done items memory holds, ordered as the database orders them (DoneInboxItems). Under
// b.mu.
func (b *inboxBook) doneItems(q db.InboxDoneQuery) []*InboxItem {
	return b.doneItemsFiltered(q, false, nil, nil)
}

func (b *inboxBook) doneItemsFiltered(
	q db.InboxDoneQuery, extVis bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) []*InboxItem {
	all := make([]*InboxItem, 0, len(b.Held().Items()))
	for _, it := range b.Held().Items() {
		all = append(all, it)
	}
	return inboxcontext.SelectDoneItems(all, q.Limit, q.Before, q.BeforeID, func(it *InboxItem) bool {
		if it.DoneAt == nil || (!q.Connectors && it.Connector != nil) || !q.Matches(it.Source, it.SourceLabel) {
			return false
		}
		return !extVis || inboxVisibilityAllowedLocked(b, it, visCfg, allowed)
	}, func(it *InboxItem) time.Time { return *it.DoneAt }, func(it *InboxItem) string { return it.ID })
}

func historyCursor(at time.Time, id string) *inboxHistoryCursor {
	return &inboxHistoryCursor{Before: at.UTC().Format(time.RFC3339Nano), BeforeID: id}
}

// storedInboxItem is a done item memory no longer holds, as GET /api/v1/inbox/{id} answers it (listed, with its
// context), read from its row; false when there is none (or no database). It is not taken back into memory.
func (s *Service) storedInboxItem(ctx context.Context, id string) (InboxItem, bool, error) {
	st := s.inboxDB()
	if st == nil {
		return InboxItem{}, false, nil
	}
	rows, err := st.DoneInboxItemsByID(ctx, []string{id})
	if err != nil || len(rows) == 0 {
		return InboxItem{}, false, err
	}
	var it InboxItem
	if json.Unmarshal(rows[0], &it) != nil || it.ID != id {
		return InboxItem{}, false, nil
	}
	b := &s.inbox
	b.Hold()
	b.Stored(&it)
	c := it.Shown()
	b.Release()
	return c, true, nil
}

// restoreInbox takes the done items of ids that only the database holds back into memory, so a reopen finds them.
func (s *Service) restoreInbox(ctx context.Context, ids []string) {
	s.syncInboxMainHandoff(ctx)
	s.inbox.RestoreDone(ctx, ids)
}
