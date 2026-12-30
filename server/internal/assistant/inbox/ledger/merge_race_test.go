package ledger

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// yielding lets the goroutines that wait for the book run each time the language is read, which a split does while it
// holds the items.
type yielding struct{ Core }

func (y yielding) Lang() i18n.Lang {
	yield()
	return y.Core.Lang()
}

func yield() {
	for range 10 {
		runtime.Gosched()
	}
}

// Two of a survivor's members are merged again right after the split let go of the items, and that merge's save fails,
// so their rows are written back whole before the split goes on. Were the split to read an id off the live rows
// outside the lock, the race detector would find it. One processor and a merge that has waited past the mutex's
// starvation limit (1ms) make the lock go straight from the split to the merge.
func TestSplitMergeFailureRestoreRace(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	type refused struct{}
	now := time.Now().UTC()
	member := func(id string) *item {
		return &item{ID: id, Source: "chat", Title: id, Last: "1", UpdatedAt: now, MergedInto: "survivor", Connector: &assistantwire.InboxConnector{Thread: id}}
	}
	x, y := member("x"), member("y")
	sv := &item{ID: "survivor", Source: "chat", Title: "survivor", Last: "1", UpdatedAt: now,
		MergedFrom: []assistantwire.InboxMergeRef{{ID: "x", Source: "chat"}, {ID: "y", Source: "chat"}}}
	b, _, st := loaded(t, sv, x, y)
	b.core = yielding{b.core}
	st.batch = nil
	st.put = func(ctx context.Context, _ string, _ []byte) error {
		if ctx.Value(refused{}) != nil {
			return errDown
		}
		return nil
	}
	merged := make(chan error, 1)
	b.mu.Lock()
	go func() {
		_, err := b.MergeBatch(context.WithValue(context.Background(), refused{}, true),
			[]MergeTarget{NewMergeTarget("x", ""), NewMergeTarget("y", "")}, nil, nil, false, now)
		merged <- err
	}()
	yield() // until it waits for the items
	for waiting := time.Now(); time.Since(waiting) < 2*time.Millisecond; {
	}
	b.mu.Unlock()
	split, err := b.UnmergeBatch(t.Context(), "survivor", now)
	if err != nil || len(split) != 3 {
		t.Fatalf("split %d rows: %v", len(split), err)
	}
	if err := <-merged; !errors.Is(err, ErrMergeFailed) {
		t.Fatalf("the merge did not run between the split's change and its save: %v", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range []*item{x, y} {
		if b.items[it.ID] != it || it.MergedInto != "" || len(it.MergedFrom) != 0 {
			t.Fatalf("%s is not back as the split left it: into %q, from %v", it.ID, it.MergedInto, it.MergedFrom)
		}
		if row := st.row(t, it.ID); row.MergedInto != "" {
			t.Fatalf("%s is stored as a member of %q", it.ID, row.MergedInto)
		}
	}
}
