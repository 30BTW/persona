package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

type flakyInboxRows struct {
	*rowStore
	err error
}

func (f *flakyInboxRows) InboxItems(ctx context.Context, since time.Time, each func([]byte) error) error {
	if f.err != nil {
		return f.err
	}
	return f.rowStore.InboxItems(ctx, since, each)
}

// The first call must run the real store read before judging: a row already handled in the database must read as
// handled even though the Book started unloaded, so a restart cannot call for an alert the owner already dealt with.
func TestItemHandledLoadsBeforeJudging(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	st := newRowStore()

	handled := &record.InboxItem{ID: "handled", Source: "larkcli", DoneAt: &now}
	raw, err := json.Marshal(handled)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(ctx, handled.ID, raw, now, &now); err != nil {
		t.Fatal(err)
	}
	open := &record.InboxItem{ID: "open", Source: "larkcli"}
	rawOpen, err := json.Marshal(open)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutInboxItem(ctx, open.ID, rawOpen, now, nil); err != nil {
		t.Fatal(err)
	}

	b, _ := newBook(t, st)

	if handled, read := b.ItemHandled(ctx, "handled"); !read || !handled {
		t.Fatalf("handled row on first read = (%v, %v), want (true, true)", handled, read)
	}
	if handled, read := b.ItemHandled(ctx, "open"); !read || handled {
		t.Fatalf("open row = (%v, %v), want (false, true)", handled, read)
	}
	if handled, read := b.ItemHandled(ctx, "missing"); !read || !handled {
		t.Fatalf("missing id after load = (%v, %v), want (true, true)", handled, read)
	}
	if handled, read := b.ItemHandled(ctx, ""); handled || read {
		t.Fatalf("empty key = (%v, %v), want (false, false)", handled, read)
	}
}

// A failed read reports unconfirmed; the next call after recovery reads the store and reports the truth.
func TestItemHandledRetriesAfterFailedRead(t *testing.T) {
	ctx := context.Background()
	flaky := &flakyInboxRows{rowStore: newRowStore(), err: errors.New("database unavailable")}
	b, _ := newBook(t, flaky)

	if handled, read := b.ItemHandled(ctx, "lark:oc_oncall:down"); handled || read {
		t.Fatalf("failed read = (%v, %v), want (false, false)", handled, read)
	}

	flaky.err = nil
	if handled, read := b.ItemHandled(ctx, "lark:oc_oncall:down"); !read || !handled {
		t.Fatalf("after recovery missing id = (%v, %v), want (true, true)", handled, read)
	}
}
