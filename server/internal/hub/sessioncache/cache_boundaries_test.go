package sessioncache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestInvalidateMachineFencesColdInFlightTickets(t *testing.T) {
	var c Cache
	k1 := keyOf("m1", "cold-sess")
	k2 := keyOf("m2", "other-sess")
	s := Session{listed: true, rev: 1}

	// Mint tickets on cold keys (no entries and no per-key fences yet).
	t1 := c.BeginRead(k1)
	t2 := c.BeginRead(k2)

	c.InvalidateMachine("m1")

	if c.TicketValid(k1, t1) {
		t.Fatal("InvalidateMachine must fence a cold ticket minted before invalidation")
	}
	if !c.TicketValid(k2, t2) {
		t.Fatal("InvalidateMachine(m1) must not invalidate unrelated machine m2")
	}
	if c.StoreRead(k1, t1, s, Query{}, latestPage("h-old", false, assistantItem(1, "stale"))) {
		t.Fatal("cold pre-invalidation ticket must not commit via StoreRead")
	}
	if _, ok := c.Lookup(k1, s, Query{}); ok {
		t.Fatal("stale StoreRead populated cache after InvalidateMachine")
	}

	// Fresh post-invalidation reads work normally, while the old ticket still cannot use StaleRead.
	fresh := c.BeginRead(k1)
	if !c.StoreRead(k1, fresh, s, Query{}, latestPage("h-new", false, assistantItem(2, "fresh"))) {
		t.Fatal("fresh post-invalidation ticket must commit")
	}
	if _, ok := c.StaleRead(k1, s, Query{}, t1); ok {
		t.Fatal("pre-invalidation cold ticket must be blocked from StaleRead")
	}
	if got, ok := c.StaleRead(k1, s, Query{}, fresh); !ok || len(got.Items()) != 1 || got.Items()[0].Text != "fresh" {
		t.Fatalf("fresh post-invalidation StaleRead failed: (%+v, %v)", got, ok)
	}
}

func TestUnsupportedFoldBackgroundQueriesAreNotCacheableAndDoNotCorruptRawEntries(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	c.Store(k, s, Query{limit: 10}, latestPage("h", false,
		userItem(1, "q1"), assistantItem(2, "a1"), userItem(3, "q2"), assistantItem(4, "a2"),
	))

	unsupported := []Query{
		{after: true, afterSeq: 2, foldBackground: true},
		{after: true, afterSeq: 2, turns: 2, foldBackground: true},
		{beforeSeq: 4, turns: 2, foldBackground: true},
		{limit: 80, foldBackground: true},
	}
	for _, q := range unsupported {
		if q.cacheable() {
			t.Fatalf("unsupported fold_background query must not be cacheable: %+v", q)
		}
		if _, ans := c.Answer(k, s, q, false); ans != AnswerNotCacheable {
			t.Fatalf("Answer(%+v) = %v, want %v", q, ans, AnswerNotCacheable)
		}
		if _, ok := c.Lookup(k, s, q); ok {
			t.Fatalf("Lookup(%+v) must not hit raw entry", q)
		}
	}

	// Storing an unsupported fold_background=1&after_seq=2 response must not overwrite or pollute raw entries.
	bgFold := proto.Item{
		ID: "fold:bg5", Seq: 5, Role: "assistant", Kind: proto.KindFold,
		Fold: &proto.Fold{Scope: proto.FoldScopeBackground, Rounds: 3, ThroughSeq: 5},
	}
	if ok := c.StoreRead(k, c.BeginRead(k), s, Query{after: true, afterSeq: 2, foldBackground: true}, Page{
		items: []proto.Item{bgFold},
		span:  Span{history: "h", fromSeq: ptr(2), toSeq: ptr(5)},
	}); ok {
		t.Fatal("unsupported fold_background after_seq page must not be stored")
	}
	got, ok := c.Lookup(k, s, Query{limit: 10})
	if !ok || len(got.Items()) != 4 {
		t.Fatalf("raw entry after rejected fold_background after_seq = (%+v, %v), want 4 raw items", got.Items(), ok)
	}
	for _, it := range got.Items() {
		if it.Kind == proto.KindFold {
			t.Fatalf("raw entry polluted with KindFold item: %+v", it)
		}
	}
}

func TestCacheEnforcesByteBudgetsOnTailBranchRecountAndMetadataOverflow(t *testing.T) {
	s := Session{listed: true, rev: 1}
	chunk := strings.Repeat("a", 3<<20) // 3 MiB

	// Fill cache close to MaxBytes (32 MiB) across 10 sessions (~30 MiB).
	var c Cache
	for i := range 10 {
		ki := keyOf("m", fmt.Sprintf("s%d", i))
		p := latestPage("h", false, userItem(1, "q"), assistantItem(2, chunk), assistantItem(10, "tail"))
		if i == 0 {
			p.committedToSeq = ptr(3)
		}
		c.Store(ki, s, Query{limit: 10}, p)
	}

	// A raised-watermark non-reread after_seq page updates tailBranches on s0 via recountLocked.
	bigBranch := []proto.BranchSummary{{BranchID: "b1", Preview: strings.Repeat("b", 3<<20)}}
	c.Store(keyOf("m", "s0"), s, Query{after: true, afterSeq: 5}, Page{
		items:          []proto.Item{assistantItem(6, "x"), assistantItem(10, "tail")},
		tailBranches:   bigBranch,
		committedToSeq: ptr(8),
		span:           Span{history: "h", fromSeq: ptr(5), toSeq: ptr(10)},
	})

	c.mu.Lock()
	total := c.total
	sum := 0
	for _, e := range c.entries {
		if e.bytes != entryBytes(e) {
			c.mu.Unlock()
			t.Fatalf("entry %+v bytes=%d != entryBytes=%d", e.key, e.bytes, entryBytes(e))
		}
		if e.bytes > MaxBytesPerSession {
			c.mu.Unlock()
			t.Fatalf("entry %+v bytes=%d exceeds MaxBytesPerSession=%d", e.key, e.bytes, MaxBytesPerSession)
		}
		sum += e.bytes
	}
	c.mu.Unlock()
	if total != sum {
		t.Fatalf("c.total=%d != sum(entries)=%d", total, sum)
	}
	if total > MaxBytes {
		t.Fatalf("c.total=%d exceeds MaxBytes=%d after tailBranches recount", total, MaxBytes)
	}

	// An empty-history entry whose tailBranches alone exceed MaxBytesPerSession must not be retained.
	var c2 Cache
	kEmpty := keyOf("m", "empty-big-branches")
	c2.Store(kEmpty, s, Query{}, Page{
		items:        nil,
		tailBranches: []proto.BranchSummary{{BranchID: "b", Preview: strings.Repeat("z", MaxBytesPerSession+1024)}},
		span:         Span{history: "h", toSeq: ptr(0)},
	})
	if c2.Len() != 0 {
		t.Fatalf("oversized non-item entry must not stay cached, len=%d", c2.Len())
	}
}

func TestHeldNeedsIDsKeepsDelegatingQuestionSessionsCountedAndDeterministic(t *testing.T) {
	interactions := []proto.Interaction{
		// Session with both a delegating question (stays counted) and a P1 card must NOT be classified as held.
		{ID: "ix-q", MachineID: "m1", SessionID: "s-q-p1", Kind: proto.IxQuestion, Delegating: true},
		{ID: "ix-p1", MachineID: "m1", SessionID: "s-q-p1", Kind: proto.IxPermission, PushLevel: assistantwire.LevelP1},
		// Sessions with purely held / supervised cards for ordering check.
		{ID: "ix-h2", MachineID: "m2", SessionID: "s-held-b", Kind: proto.IxPermission, PushLevel: assistantwire.LevelP1},
		{ID: "ix-h1", MachineID: "m1", SessionID: "s-held-a", Kind: proto.IxPermission, PushLevel: assistantwire.LevelP2},
		{ID: "ix-s2", MachineID: "m2", SessionID: "s-sup-b", Kind: proto.IxPermission, Delegating: true},
		{ID: "ix-s1", MachineID: "m1", SessionID: "s-sup-a", Kind: proto.IxScreen, Delegating: true},
	}

	wantHeld := []string{sessionlist.ListID("m1", "s-held-a"), sessionlist.ListID("m2", "s-held-b")}
	wantSup := []string{sessionlist.ListID("m1", "s-sup-a"), sessionlist.ListID("m2", "s-sup-b")}
	for range 20 {
		held, sup := HeldNeedsIDs(interactions, true)
		if !slices.Equal(held, wantHeld) {
			t.Fatalf("held = %v, want %v", held, wantHeld)
		}
		if !slices.Equal(sup, wantSup) {
			t.Fatalf("supervised = %v, want %v", sup, wantSup)
		}
	}
}

func TestOriginBookEnforcesCapacityAndPrunesExpiredMachines(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	now := base
	var mu sync.Mutex
	book := &OriginBook{
		Now:  func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		Wait: time.Second,
	}

	ask := func(_ context.Context, p sessionlist.Place) (string, int) {
		if strings.HasPrefix(p.Machine, "old-") {
			return "", OriginUnsupported
		}
		return "github.com/org/" + p.Key, OriginSaid
	}

	// Exceed OriginsKept within OriginFresh (same minute): entries must still stay bounded.
	total := OriginsKept + 64
	places := make([]sessionlist.Place, 0, total)
	for i := range total {
		p := sessionlist.Place{Machine: fmt.Sprintf("m-%04d", i%32), Key: fmt.Sprintf("/repo/%05d", i)}
		places = append(places, p)
	}
	for i := 0; i < len(places); i += 128 {
		end := min(i+128, len(places))
		book.OriginsOf(context.Background(), places[i:end], ask)
	}
	book.OriginsOf(context.Background(), []sessionlist.Place{{Machine: "old-node", Key: "/legacy"}}, ask)
	if !book.WaitForAsks(context.Background()) {
		t.Fatal("WaitForAsks timed out")
	}

	// Trigger one more read to observe post-completion pruning.
	book.OriginsOf(context.Background(), []sessionlist.Place{{Machine: "m-0000", Key: "/repo/fresh"}}, ask)
	book.WaitForAsks(context.Background())

	book.mu.Lock()
	nEntries := len(book.entries)
	book.mu.Unlock()
	if nEntries > OriginsKept {
		t.Fatalf("OriginBook entries = %d, exceeds OriginsKept=%d", nEntries, OriginsKept)
	}

	// Advance past OriginFresh and verify expired silent/slot state is reclaimed.
	mu.Lock()
	now = base.Add(OriginFresh + time.Minute)
	mu.Unlock()
	// Fill past cap or trigger prune with fresh places after OriginFresh.
	book.OriginsOf(context.Background(), []sessionlist.Place{{Machine: "live-m", Key: "/live"}}, ask)
	book.WaitForAsks(context.Background())
	// Force prune cycle when over cap by advancing clock again after checking silent pruning.
	book.mu.Lock()
	book.pruneLocked(now)
	_, silentStill := book.silent["old-node"]
	_, oldSlotStill := book.slots["old-node"]
	book.mu.Unlock()
	if silentStill {
		t.Fatal("expired silent machine entry was not reclaimed")
	}
	if oldSlotStill {
		t.Fatal("unused slot channel for departed machine was not reclaimed")
	}
}

func TestOriginBookAskAbortReleasesSlotAndUnblocksWaiters(t *testing.T) {
	book := &OriginBook{Wait: time.Second}
	p := sessionlist.Place{Machine: "m1", Key: "/abort-repo"}
	var calls atomic.Int32
	origins, pending := book.OriginsOf(context.Background(), []sessionlist.Place{p}, func(_ context.Context, _ sessionlist.Place) (string, int) {
		calls.Add(1)
		runtime.Goexit()
		return "", OriginUnanswered
	})
	if pending {
		t.Fatal("aborted ask left entry permanently pending")
	}
	if origins[p] != "" || calls.Load() != 1 {
		t.Fatalf("unexpected origin result after abort: origins=%v calls=%d", origins, calls.Load())
	}
	if !book.WaitForAsks(context.Background()) {
		t.Fatal("WaitForAsks blocked after aborted ask")
	}
	book.mu.Lock()
	slotUsed := len(book.slots["m1"])
	book.mu.Unlock()
	if slotUsed != 0 {
		t.Fatalf("OriginAsks slot leaked after abort: len=%d", slotUsed)
	}
}

func TestWatchRetryConfigureClonesDelaysAndHandlesNilReceiver(t *testing.T) {
	var nilRetry *WatchRetry
	nilRetry.Configure([]time.Duration{time.Millisecond}, nil)

	var r WatchRetry
	delays := []time.Duration{0, 0, 0, 0}
	entered := make(chan struct{}, 4)
	gate := make(chan struct{}, 4)
	r.Configure(delays, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error {
		entered <- struct{}{}
		<-gate
		return nil
	})
	done := make(chan struct{})
	if !r.Schedule(context.Background(), "s1", nil, func(_ context.Context) bool {
		return false
	}) {
		t.Fatal("Schedule failed")
	}
	<-entered
	// Mutating the caller's slice concurrently with the retry goroutine must not race or affect delays.
	for i := range delays {
		delays[i] = time.Hour
	}
	close(gate)
	go func() {
		waitFor(t, "retry completion", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return len(r.active) == 0
		})
		close(done)
	}()
	<-done
}

func TestFleetListTakeGuardsRawsLengthAndApplyClonesOrder(t *testing.T) {
	var fl FleetList
	epoch := new(byte)

	// Mismatched len(raws) != len(p.Sessions) must not panic; it resets to unknown.
	fl.Take(epoch, assistantwire.FleetSessions{
		MachineID: "m1",
		Sessions:  []proto.Session{{SessionID: "s1"}},
	}, []string{`{"session_id":"s1"}`, `{"session_id":"extra"}`}, 0)
	if fl.raws != nil {
		t.Fatal("mismatched raws length must leave FleetList unknown")
	}

	// Apply with nil p.Order must return an isolated order slice not aliased to internal b.order.
	fl.Take(epoch, assistantwire.FleetSessions{
		MachineID: "m1",
		Sessions:  []proto.Session{{SessionID: "s1"}, {SessionID: "s2"}},
	}, []string{`{"session_id":"s1"}`, `{"session_id":"s2"}`}, 0)
	base := 0
	full, order, patches := fl.Apply(epoch, assistantwire.FleetSessionsPatch{
		MachineID: "m1",
		Base:      &base,
		Rows:      map[wireids.SessionID]assistantwire.FleetSessionRow{"s1": assistantwire.FleetSessionRow(`{"session_id":"s1","title":"u"}`)},
	}, 64<<10)
	if full == nil || patches != 1 || !slices.Equal(order, []wireids.SessionID{"s1", "s2"}) {
		t.Fatalf("unexpected Apply result: full=%v order=%v patches=%d", len(full), order, patches)
	}
	// A subsequent Take overwrites internal b.order; the previously returned order slice must stay intact.
	fl.Take(epoch, assistantwire.FleetSessions{
		MachineID: "m1",
		Sessions:  []proto.Session{{SessionID: "s9"}},
	}, []string{`{"session_id":"s9"}`}, 1)
	if !slices.Equal(order, []wireids.SessionID{"s1", "s2"}) {
		t.Fatalf("Apply returned aliased order slice that Take mutated: %v", order)
	}
}

func TestSpaceBookCarryOverIsolationAndSteadyListExpiryCleanup(t *testing.T) {
	var b SpaceBook
	// Nil carry callback must be a safe no-op.
	b.CarryOver([]assistantwire.TodoSpaceRenamed{{MachineID: "m1", Old: "a", New: "b"}}, nil, 0, 1)

	// Mutating the caller's renamed slice after CarryOver returns must not race with the background goroutine.
	batch := []assistantwire.TodoSpaceRenamed{{MachineID: "m1", Old: "old-a", New: "new-a"}}
	gate := make(chan struct{})
	var got assistantwire.TodoSpaceRenamed
	b.CarryOver(batch, func(r assistantwire.TodoSpaceRenamed) bool {
		<-gate
		got = r
		return true
	}, 0, 1)
	batch[0].Old = "mutated"
	close(gate)
	<-b.carried
	if got.Old != "old-a" {
		t.Fatalf("CarryOver observed mutated caller slice: %+v", got)
	}

	// Expired Gone sessions must be swept even when the live session list never changes.
	var b2 SpaceBook
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	live := []proto.Session{in("s-live", "w1", "main")}
	b2.Take("m1", []proto.Session{in("s-live", "w1", "main"), in("s-gone", "w2", "temp")}, t0)
	b2.Take("m1", live, t0.Add(time.Minute))
	// Advance past placeMemory with the exact same live list.
	b2.Take("m1", live, t0.Add(placeMemory+2*time.Hour))
	b2.mu.Lock()
	_, stillRemembered := b2.machines["m1"].at["s-gone"]
	b2.mu.Unlock()
	if stillRemembered {
		t.Fatal("expired Gone session was retained indefinitely across unchanged live lists")
	}
}

func TestBacklogErrorFrameHandlesJSONNullRaw(t *testing.T) {
	frame := BacklogErrorFrame([]byte("null"), "m1", "s1", 0, 0, context.DeadlineExceeded, BacklogTip{})
	if frame["type"] != "error" || frame["machine_id"] != "m1" || frame["session_id"] != "s1" {
		t.Fatalf("unexpected frame for null raw: %+v", frame)
	}
}

func TestIndexStateZeroMarkIndexedShortReuseAndDeterministicCrossFold(t *testing.T) {
	var s IndexState
	s.MarkIndexed("m1")
	if !s.Indexed("m1") {
		t.Fatal("MarkIndexed on zero IndexState did not record machine")
	}

	raw, _ := json.Marshal(proto.Session{SessionID: "s1", MachineID: "m1"})
	res := PlanIndexPass(IndexPass{
		Mid:        "m1",
		List:       []proto.Session{{SessionID: "s1", MachineID: "m1"}},
		Encoded:    []SentRow{{ID: "s1", Raw: raw}},
		AllowReuse: true,
		ReuseItems: func(_ []string) []sessionlist.Item { return nil }, // shorter than len(ids)
	})
	if len(res.Items) != 1 || res.Items[0].ID != sessionlist.ListID("m1", "s1") {
		t.Fatalf("PlanIndexPass with short ReuseItems = %+v", res.Items)
	}

	book := NewCrossFoldBook()
	for _, child := range []string{"m-d", "m-b", "m-a", "m-c"} {
		book.Update(child, map[string]bool{"parent": true})
	}
	want := []string{"m-a", "m-b", "m-c", "m-d"}
	for range 20 {
		if got := book.Dependents("parent", nil); !slices.Equal(got, want) {
			t.Fatalf("Dependents = %v, want deterministic sorted %v", got, want)
		}
	}
}

// Pages are frozen when the first one is read. Those with a row that nobody is given any more are not read further, of a list, of a search
// in the archive and of a search that found it folded under another row. A page given while the machine's rows still have it ends with
// the pass that takes it out, one with other rows alone never.
func TestPagesOfAWithheldRowEnd(t *testing.T) {
	row := func(id string) proto.Session {
		return proto.Session{MachineID: "m1", SessionID: id, Title: "Kept title of " + id, UpdatedAt: time.Unix(int64(len(id)), 0)}
	}
	side := row("side")
	side.SetFold("home", proto.FoldedAsSide, "", nil)
	live, old := []proto.Session{row("chat"), row("home"), side, row("plain")}, row("old")
	old.Archived = true
	var s IndexState
	s.EnableTold()
	pass := func(rows ...proto.Session) {
		in := IndexPass{Mid: "m1", List: rows}
		for i := range rows {
			raw, _ := json.Marshal(rows[i])
			in.Encoded = append(in.Encoded, SentRow{ID: rows[i].SessionID, Raw: raw})
		}
		plan := PlanIndexPass(in)
		s.TransportIndex().ReplaceOwned("m1", plan.Manager, plan.Items)
		s.IndexTold(in, plan, Told{})
	}
	withhold := func(ids ...wireids.SessionID) { s.ArchivedTold("m1", nil, &ids) }
	document := func(item sessionlist.Item) (sessionlist.SearchDocument, error) {
		if item.ID == sessionlist.ListID("m1", "home") {
			return sessionlist.SearchDocument{Title: "Found by its side session alone"}, nil
		}
		return sessionlist.SearchDocument{Title: "Kept title"}, nil
	}
	search := sessionlist.Options{Limit: 1, Search: "Kept", SearchContext: &sessionlist.SearchContext{Document: document}}
	inArchive, roots := search, search
	inArchive.IncludeArchived, roots.Roots = true, true
	inArchive.SearchContext = &sessionlist.SearchContext{Document: document, ArchivedItems: ArchivedSearchItems([]ArchiveSource{{MachineID: "m1", Rows: func() ([]proto.Session, []proto.Session, func(proto.Session) bool) {
		return []proto.Session{old}, nil, func(proto.Session) bool { return false }
	}}}, "", nil, nil)}
	for of, index := range map[string]*sessionlist.Index{"apps": s.TransportIndex(), "extensions": s.ToldIndex()} {
		for _, tc := range []struct {
			what     string
			query    sessionlist.Options
			withheld wireids.SessionID
			ended    bool
		}{
			{"a list with it", sessionlist.Options{Limit: 1}, "chat", true},
			{"a list without the archived one", sessionlist.Options{Limit: 1}, "old", false},
			{"a search in the archive", inArchive, "old", true},
			{"a search that did not ask for the archive", search, "old", false},
			{"a search that found it in another row", roots, "side", true},
			{"the same id elsewhere", sessionlist.Options{Limit: 1}, "nowhere", false},
		} {
			withhold()
			pass(live...)
			first, err := index.Query(tc.query)
			if err != nil || first.NextCursor == "" {
				t.Fatalf("%s: the first page: %+v, %v", tc.what, first, err)
			}
			withhold(tc.withheld)
			again := tc.query
			again.Cursor = first.NextCursor
			_, err = index.Query(again)
			var said *sessionlist.Error
			if ended := errors.As(err, &said) && said.Code == "cursor_expired"; ended != tc.ended || !tc.ended && err != nil {
				t.Errorf("%s, to %s: the next page: %v", tc.what, of, err)
			}
		}
		withhold("chat")
		pass(live...)
		between, err := index.Query(sessionlist.Options{Limit: 1}) // told, and its rows are still to be replaced
		pass(live[1:]...)
		if _, later := index.Query(sessionlist.Options{Limit: 1, Cursor: between.NextCursor}); err != nil || later == nil {
			t.Errorf("to %s: a page from between goes on: %v", of, err)
		}
	}
}

func TestHistoryReadsCompositeKeyExpiryCleanupAndDeterministicEviction(t *testing.T) {
	var r HistoryReads
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// NUL bytes inside machine or session ID must never collide across machines.
	r.Remember("a\x00b", "c", now)
	if r.Readable("a", "b\x00c", now) {
		t.Fatal("HistoryReads collided across NUL boundary between machine and session ID")
	}
	if !r.Readable("a\x00b", "c", now) {
		t.Fatal("exact key should remain readable")
	}

	// Expired grant should be reclaimed when checked by Readable.
	if r.Readable("a\x00b", "c", now.Add(HistoryKeep+time.Second)) {
		t.Fatal("expired grant must not be readable")
	}
	r.mu.Lock()
	remaining := len(r.at)
	r.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expired grant remained in map after Readable: len=%d", remaining)
	}

	// Tied timestamps at capacity must evict deterministically.
	oldMax := HistoryReadMax
	HistoryReadMax = 2
	t.Cleanup(func() { HistoryReadMax = oldMax })
	for range 20 {
		var tied HistoryReads
		tied.Remember("m", "s-b", now)
		tied.Remember("m", "s-a", now)
		tied.Remember("m", "s-c", now)
		if tied.Readable("m", "s-a", now) || !tied.Readable("m", "s-b", now) || !tied.Readable("m", "s-c", now) {
			t.Fatalf("tied-timestamp eviction was non-deterministic")
		}
	}
}
