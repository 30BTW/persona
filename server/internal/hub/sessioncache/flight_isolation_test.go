package sessioncache

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

func TestReadSeparatesFlightsBySessionRevision(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	rev1 := Session{listed: true, rev: 1}
	rev2 := Session{listed: true, rev: 2}

	started1 := make(chan struct{})
	release1 := make(chan struct{})
	started2 := make(chan struct{})
	release2 := make(chan struct{})
	var calls atomic.Int32

	read1 := func(ctx context.Context) (Page, error) {
		calls.Add(1)
		close(started1)
		<-release1
		return latestPage("h", false, assistantItem(1, "rev-1")), nil
	}
	read2 := func(ctx context.Context) (Page, error) {
		calls.Add(1)
		close(started2)
		<-release2
		return latestPage("h", false, assistantItem(1, "rev-1"), assistantItem(2, "rev-2")), nil
	}

	out1 := make(chan answer, 1)
	go func() {
		p, err := c.Read(context.Background(), k, rev1, Query{}, read1)
		out1 <- answer{p, err}
	}()
	<-started1

	out2 := make(chan answer, 1)
	go func() {
		p, err := c.Read(context.Background(), k, rev2, Query{}, read2)
		out2 <- answer{p, err}
	}()

	// A rev-2 reader must launch its own remote read instead of joining the in-flight rev-1 read.
	waitFor(t, "rev-2 flight to start separately", func() bool { return calls.Load() == 2 })
	<-started2

	close(release1)
	close(release2)
	res1 := <-out1
	res2 := <-out2
	if res1.err != nil || res2.err != nil {
		t.Fatalf("unexpected errors: rev1=%v rev2=%v", res1.err, res2.err)
	}
	if len(res2.page.Items()) != 2 || res2.page.Items()[1].Text != "rev-2" {
		t.Fatalf("rev-2 reader received stale rev-1 page: %+v", res2.page.Items())
	}
}

func TestReadBypassesSingleflightForAssistantAndDeletedSessions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session Session
	}{
		{"assistant", Session{listed: true, assistant: true, rev: 1}},
		{"deleted", Session{listed: true, deleted: true, rev: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c Cache
			k := keyOf("m", "s")
			r := newRemote(latestPage("h", false, assistantItem(1, "one")))
			var wg sync.WaitGroup
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := c.Read(context.Background(), k, tc.session, Query{}, r.read); err != nil {
						t.Error(err)
					}
				}()
			}
			waitFor(t, "both non-cached session reads to execute independently", func() bool { return r.calls.Load() == 2 })
			close(r.release)
			wg.Wait()
		})
	}
}

func TestReadIsolatesPageMetadataAcrossCoWaiters(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	page := Page{
		items:           []proto.Item{assistantItem(1, "one")},
		tailBranches:    []proto.BranchSummary{{BranchID: "b1", Preview: "orig"}},
		committedToSeq:  ptr(1),
		timelineEntries: []timelinewire.TimelineEntryMeta{{ID: "tl-1"}},
		span:            Span{history: "h", fromSeq: ptr(0), toSeq: ptr(1), clearFloorSeq: ptr(0)},
	}
	r := newRemote(page)

	a1 := readAsync(&c, context.Background(), k, s, Query{}, r)
	waitFor(t, "first waiter", func() bool { return c.waitersOf(k, Query{}) == 1 })
	a2 := readAsync(&c, context.Background(), k, s, Query{}, r)
	waitFor(t, "second waiter", func() bool { return c.waitersOf(k, Query{}) == 2 })
	close(r.release)

	res1 := <-a1
	res2 := <-a2
	if res1.err != nil || res2.err != nil {
		t.Fatalf("unexpected errors: %v, %v", res1.err, res2.err)
	}
	// Mutating returned mutable fields on one waiter's page must not affect the co-waiter.
	res1.page.tailBranches[0].Preview = "mutated"
	res1.page.timelineEntries[0].ID = "mutated"
	*res1.page.FromSeq() = 99
	*res1.page.ToSeq() = 99
	*res1.page.ClearFloorSeq() = 99
	*res1.page.committedToSeq = 99

	if res2.page.tailBranches[0].Preview != "orig" {
		t.Fatalf("co-waiter tailBranches mutated: %+v", res2.page.tailBranches)
	}
	if res2.page.timelineEntries[0].ID != "tl-1" {
		t.Fatalf("co-waiter timelineEntries mutated: %+v", res2.page.timelineEntries)
	}
	if *res2.page.FromSeq() != 0 || *res2.page.ToSeq() != 1 || *res2.page.ClearFloorSeq() != 0 || *res2.page.committedToSeq != 1 {
		t.Fatalf("co-waiter span/committed pointers aliased: from=%d to=%d clear=%d committed=%d",
			*res2.page.FromSeq(), *res2.page.ToSeq(), *res2.page.ClearFloorSeq(), *res2.page.committedToSeq)
	}
}

func TestReadFlightAbortUnblocksWaitersAndReleasesSlot(t *testing.T) {
	var c Cache
	k := keyOf("m", "s-abort")
	s := Session{listed: true, rev: 1}

	entered := make(chan struct{})
	release := make(chan struct{})
	abortingRead := func(_ context.Context) (Page, error) {
		close(entered)
		<-release
		runtime.Goexit()
		return Page{}, nil
	}

	run := func() <-chan answer {
		ch := make(chan answer, 1)
		go func() {
			p, err := c.Read(context.Background(), k, s, Query{}, abortingRead)
			ch <- answer{p, err}
		}()
		return ch
	}

	w1 := run()
	<-entered
	w2 := run()
	waitFor(t, "both waiters on aborting flight", func() bool { return c.waitersOf(k, Query{}) == 2 })
	close(release)

	res1, res2 := <-w1, <-w2
	if !errors.Is(res1.err, context.Canceled) || !errors.Is(res2.err, context.Canceled) {
		t.Fatalf("waiters got (%v, %v), want context.Canceled for both", res1.err, res2.err)
	}
	if c.waitersOf(k, Query{}) != 0 {
		t.Fatal("aborted flight leaked entry in active read map")
	}

	// A subsequent healthy read must succeed cleanly on the same key.
	got, err := c.Read(context.Background(), k, s, Query{}, func(_ context.Context) (Page, error) {
		return latestPage("h", false, assistantItem(1, "recovered")), nil
	})
	if err != nil || len(got.Items()) != 1 || got.Items()[0].Text != "recovered" {
		t.Fatalf("subsequent read after abort failed: (%+v, %v)", got, err)
	}
}
