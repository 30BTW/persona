package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type item = record.InboxItem

var errDown = errors.New("the database is down")

// rowStore is the database's inbox in memory. put and drop, when set, run first in each write and deletion, with no
// lock of the book's items held, and fail it with their error.
type rowStore struct {
	*platformtest.MemStore
	mu      sync.Mutex
	rows    map[string][]byte
	done    map[string]*time.Time
	writes  map[string]int
	batches []int
	batch   error
	put     func(ctx context.Context, id string, data []byte) error
	drop    func(ctx context.Context) error
	cut     int // the read breaks off after this many rows (0: never)
}

func newRowStore() *rowStore {
	return &rowStore{MemStore: &platformtest.MemStore{}, rows: map[string][]byte{}, done: map[string]*time.Time{}, writes: map[string]int{}, batch: errDown}
}

func (s *rowStore) PutInboxItem(ctx context.Context, id string, data []byte, _ time.Time, doneAt *time.Time) error {
	if s.put != nil {
		if err := s.put(ctx, id, data); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[id], s.done[id] = data, doneAt
	s.writes[id]++
	return nil
}

func (s *rowStore) PutInboxItems(ctx context.Context, rows []db.InboxRow) error {
	s.mu.Lock()
	s.batches = append(s.batches, len(rows))
	s.mu.Unlock()
	if s.batch != nil {
		return s.batch
	}
	for _, r := range rows {
		if err := s.PutInboxItem(ctx, r.ID, r.Data, r.UpdatedAt, r.DoneAt); err != nil {
			return err
		}
	}
	return nil
}

func (s *rowStore) InboxItems(_ context.Context, since time.Time, each func([]byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, raw := range s.rows {
		if n++; s.cut > 0 && n > s.cut {
			return errDown
		}
		if d := s.done[id]; d == nil || d.After(since) {
			if err := each(raw); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *rowStore) DoneInboxItemsByID(_ context.Context, ids []string) (out [][]byte, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if s.done[id] != nil {
			out = append(out, s.rows[id])
		}
	}
	return out, nil
}

func (s *rowStore) DeleteInboxSource(ctx context.Context, source string, ids []string) (gone []string, _ error) {
	if s.drop != nil {
		if err := s.drop(ctx); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, raw := range s.rows {
		var it item
		_ = json.Unmarshal(raw, &it)
		if it.Source == source || slices.Contains(ids, id) {
			delete(s.rows, id)
			delete(s.done, id)
			gone = append(gone, id)
		}
	}
	return gone, nil
}

func (s *rowStore) PurgeInboxItems(_ context.Context, before time.Time) (n int64, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, d := range s.done {
		if d != nil && d.Before(before) {
			delete(s.rows, id)
			delete(s.done, id)
			n++
		}
	}
	return n, nil
}

func (*rowStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (*rowStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (*rowStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (*rowStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) { return nil, nil }

func (s *rowStore) has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[id] != nil
}

// row is the stored item.
func (s *rowStore) row(t *testing.T, id string) *item {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	it := &item{}
	if err := json.Unmarshal(s.rows[id], it); err != nil {
		t.Fatalf("row %s: %v", id, err)
	}
	return it
}

// host is everything around a book: the clock stands where a test puts it, and what follows a save is only recorded.
type host struct {
	t     testing.TB
	store platform.Store

	mu        sync.Mutex
	now       time.Time // zero: the real one
	forgotten []string
	changed   []string // the announced ids
	announced int
	delivered chan *item
	stopped   []inboxautoagent.HardBrakeTarget
	resumed   int
	counts    int
	count     func()
}

func (h *host) Store() platform.Store { return h.store }
func (h *host) Now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.now.IsZero() {
		return time.Now()
	}
	return h.now
}
func (*host) Lang() i18n.Lang                 { return i18n.En }
func (h *host) Logf(f string, a ...any)       { h.t.Logf(f, a...) }
func (*host) LoadBeside(context.Context) bool { return true }
func (*host) Configure(context.Context)       {}
func (*host) Handoffs(context.Context)        {}
func (*host) ItemsLoaded(context.Context)     {}
func (*host) Account() int                    { return 1 }
func (*host) RuleVisibility(context.Context, bool) (inboxcontext.RuleVisSnapshot, bool) {
	return inboxcontext.RuleVisSnapshot{}, false
}
func (h *host) Forgotten(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.forgotten = append(h.forgotten, id)
}
func (h *host) Changed(_ context.Context, items []assistantwire.InboxChangedItem) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.announced++
	for _, it := range items {
		h.changed = append(h.changed, it.ID)
	}
}
func (*host) Filed(context.Context, feed.FilingUpdate) {}
func (*host) Arrived()                                 {}
func (h *host) Stop(_ context.Context, c []inboxautoagent.HardBrakeTarget) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = append(h.stopped, c...)
}
func (h *host) Resume(context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.resumed++
}
func (h *host) Deliver(_ context.Context, it *item) { h.delivered <- it }
func (h *host) Counter() Counter                    { return h }
func (h *host) Tell() {
	if h.count != nil {
		h.count()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counts++
}
func (*host) Update([][2]string, []db.LogicalConversation, bool, i18n.Lang, func(a, b string) bool) bool {
	return false
}
func (*host) NormalizeTitle(_, _, _ string, _ *string) bool { return false }

func newBook(t testing.TB, store platform.Store) (*Book, *host) {
	h := &host{t: t, store: store, delivered: make(chan *item, 100)}
	return New(h, h, h, &inboxautoagent.HardBrakeQueue{}, h, nil, nil), h
}

// loaded is a book that has read its store, with the items put in.
func loaded(t testing.TB, items ...*item) (*Book, *host, *rowStore) {
	t.Helper()
	st := newRowStore()
	b, h := newBook(t, st)
	if err := b.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range items {
		b.Publish(it.ID, it)
	}
	return b, h, st
}

func (b *Book) state(it *item) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(record.StateOf(it))
}

// within fails the test when done is not closed in time.
func within(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}
