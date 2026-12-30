//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

// inboxBatchMemStore is an inboxMemStore that also writes many items at once, as the database does (PutInboxItems).
type inboxBatchMemStore struct {
	*inboxMemStore
	batches   [][]string
	batchFail error // PutInboxItems fails, storing none
}

func (s *inboxBatchMemStore) PutInboxItems(ctx context.Context, rows []db.InboxRow) error {
	s.imu.Lock()
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	s.batches = append(s.batches, ids)
	fail := s.batchFail
	s.imu.Unlock()
	if fail != nil {
		return fail
	}
	for _, r := range rows {
		_ = s.PutInboxItem(ctx, r.ID, r.Data, r.UpdatedAt, r.DoneAt)
	}
	return nil
}

func inboxSaveItems(n int) []*record.InboxItem {
	items := make([]*record.InboxItem, n)
	for i := range items {
		items[i] = &record.InboxItem{ID: fmt.Sprintf("example:%d", i), Source: "example", Kind: "review_requested", Title: "示例", UpdatedAt: time.Now()}
	}
	return items
}

func registerInboxSaveItems(s *Service, items []*record.InboxItem) {
	s.inbox.Hold()
	defer s.inbox.Release()
	for _, it := range items {
		s.inbox.look().Items()[it.ID] = it
	}
}

// BenchmarkSaveInbox is saveInbox writing a round's n changed items to Postgres (PERSONA_TEST_DATABASE_URL).
func BenchmarkSaveInbox(b *testing.B) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		b.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		b.Fatal(err)
	}
	defer database.Close()
	if err := database.TruncateForTest(ctx); err != nil {
		b.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return database }, Logf: func(string, ...any) {}})
	if err := s.inboxReady(ctx); err != nil {
		b.Fatal(err)
	}
	for _, n := range []int{10, 300} {
		items := inboxSaveItems(n)
		registerInboxSaveItems(s, items)
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			for b.Loop() {
				s.inbox.Save(ctx, s.inbox.inboxRefs(items))
			}
		})
	}
}

// Once the database refuses a manager that lost the writer lease, what it changes is given back, announced to nobody and
// tells no conversation, and the row stays the new writer's.
func TestInboxSaveAfterTheWriterLeaseIsLost(t *testing.T) {
	ctx, database := t.Context(), managerDB(t)
	mine, err := database.AcquireManagerWriterLease(ctx, "leaving", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	database.SetWriterLease(mine)
	database.SetWriterFenceMode(db.WriterFenceModeEnforce) // the default only counts such a write
	f, in, st := newFakeHub().withMachine(), newFakeInbox(), repositorystore.New(database)
	f.inbox = in
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	h := &inboxHub{Service: s, f: f, in: in}
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	waitNeedsYouIdle(t, s)
	it := filingItem(h, "item")
	filingConversation(h, it, "filing-session")
	it.Agent.Pending, it.Agent.Wake = nil, false // it is owed nothing
	if failed := s.inbox.Save(ctx, s.inbox.inboxRefs([]*record.InboxItem{it})); len(failed) != 0 {
		t.Fatalf("save with the lease: %v", failed)
	}
	row := func() (raw string) {
		if err := database.InboxItems(ctx, time.Time{}, func(b []byte) error { raw = string(b); return nil }); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before, stored, told := stateOf(h, it), row(), len(in.changes())
	if _, err := database.TakeoverManagerWriterLease(ctx, "arriving", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.setInboxDone(ctx, it.ID, true, false); err != ledger.ErrNotPersisted {
		t.Errorf("filing without the lease: %v", err)
	}
	s.inbox.Hold()
	w := ledger.BeginWrite(it)
	it.Title = "Changed"
	s.inbox.Settle(w)
	s.inbox.Release()
	if failed := s.inbox.SaveWrites(ctx, []*ledger.Write{w}, "a change"); !failed[it.ID] || !w.Undone() {
		t.Errorf("a change without the lease: failed %v, undone %v", failed, w.Undone())
	}
	s.deliverNotes(ctx, s.inbox.inboxRef(it))
	if got := stateOf(h, it); got != before || row() != stored || changedAfter(h, told, it.ID) || len(f.sentToAgents()) != 0 {
		t.Errorf("without the lease:\nitem   %s\nbefore %s\nrow    %s\nbefore %s\nannounced %v, told %v", got, before, row(), stored,
			changedAfter(h, told, it.ID), f.sentToAgents())
	}
}

// Changes, filings whose rows fail now and then, and rounds that move the same items: whatever order they come in,
// memory ends as the rows are, and no failed filing leaves its mark.
func TestInboxSavesFilingsAndRoundsInterleave(t *testing.T) {
	const threads, turns = 3, 60
	now := time.Now().Add(-time.Hour)
	at := func(i, n int) connector.InboxThing {
		x := thing(fmt.Sprintf("m%d", n), now.Add(time.Duration(n)*time.Second))
		x.Thread, x.Tier = fmt.Sprintf("example-org/example-repo#%d", i), record.TierFYI
		return x
	}
	first := make([]connector.InboxThing, threads)
	for i := range first {
		first[i] = at(i, 0)
	}
	h, st, c := roundHub(t, false, first...)
	h.round(t, roundPoll)
	items := make([]*record.InboxItem, threads)
	for i := range items {
		items[i] = itemOf(h, "example", first[i].Thread)
	}
	type failing struct{}
	inner := st.inboxBatchMemStore.inboxMemStore
	over := &inboxOver{inboxMemStore: inner, putInboxItem: func(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
		if ctx.Value(failing{}) != nil {
			return errMuteStoreDown
		}
		return inner.PutInboxItem(ctx, id, data, updatedAt, doneAt)
	}}
	h.Service.setStore(func() Store { return over })
	var all sync.WaitGroup
	all.Go(func() {
		for n := range turns {
			it := items[n%threads]
			h.Service.inbox.Hold()
			w := ledger.BeginWrite(it)
			it.Summary = fmt.Sprintf("changed %d", n)
			h.Service.inbox.Settle(w)
			h.Service.inbox.Release()
			h.Service.inbox.SaveWrites(t.Context(), []*ledger.Write{w}, "a change")
		}
	})
	all.Go(func() {
		for n := range turns {
			ctx := t.Context()
			if n%2 == 1 {
				ctx = context.WithValue(ctx, failing{}, true)
			}
			_, err := h.Service.setInboxDone(ctx, items[n%threads].ID, true, false)
			if (err != nil) != (n%2 == 1) {
				t.Errorf("filing %d: %v", n, err)
			}
			if _, err := h.Service.setInboxDone(t.Context(), items[n%threads].ID, false, false); err != nil {
				t.Errorf("reopening %d: %v", n, err)
			}
		}
	})
	all.Go(func() {
		for n := range turns {
			things := make([]connector.InboxThing, threads)
			for i := range things {
				things[i] = at(i, n+1)
			}
			c.things = things
			h.round(t, roundPoll)
		}
	})
	all.Wait()
	WaitInbox(h.Service)
	live := map[string]string{}
	h.Service.inbox.Hold()
	for id, it := range h.Service.inbox.look().Items() {
		live[id] = string(mustJSON(it))
		if h.Service.inbox.look().Filing(id) {
			t.Errorf("%s still has a filing under way", id)
		}
	}
	h.Service.inbox.Release()
	inner.imu.Lock()
	defer inner.imu.Unlock()
	if len(inner.rows) != len(live) || len(live) < threads {
		t.Errorf("%d rows, %d items", len(inner.rows), len(live))
	}
	for id, raw := range live {
		if string(inner.rows[id]) != raw {
			t.Errorf("%s\nmemory %s\nrow    %s", id, raw, inner.rows[id])
		}
	}
}
