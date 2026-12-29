package todolist_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorSnapshotsTTLBoundAndEviction(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	version, writes := projectionVersion("v1"), uint64(1)
	source := todolist.NewSource(&version, false, clock, func() todolist.Version {
		return todolist.NewVersion(writes, 1, 1, "")
	})
	var proj todolist.Projection[string]
	var builds atomic.Int32
	build := func(label string) func(context.Context) (string, error) {
		return func(context.Context) (string, error) {
			builds.Add(1)
			return label, nil
		}
	}

	ctx := i18n.With(t.Context(), i18n.En)
	val, pinned, pin, err := proj.ReadOrCursor(ctx, source, "", "owner_rows", nil,
		func(v string) string { return v }, func(string) int { return 1 << 20 }, build("snap-1"))
	if err != nil || val != "snap-1" || pinned != "" || pin == nil || builds.Load() != 1 {
		t.Fatalf("page 1: val=%q pinned=%q builds=%d err=%v", val, pinned, builds.Load(), err)
	}
	token1 := pin(val)
	if token1 == "" {
		t.Fatal("expected non-empty snapshot token")
	}
	// Duplicate pin of the same revision reuses the existing slot and token.
	if dup := pin(val); dup != token1 {
		t.Fatalf("duplicate pin token = %q, want %q", dup, token1)
	}
	if count, total := proj.CursorStats(now); count != 1 || total != 1<<20 {
		t.Fatalf("after dedup pin: count=%d total=%d", count, total)
	}

	// Mutate write counter: a continuation page with token1 hits the 30s snapshot with zero rebuilds,
	// whereas a fresh page-1 read (empty token) immediately sees the new state.
	writes++
	version = "v2"
	got, hitToken, _, err := proj.ReadOrCursor(ctx, source, token1, "owner_rows", nil,
		func(v string) string { return v }, func(string) int { return 1 << 20 }, build("should-not-build"))
	if err != nil || got != "snap-1" || hitToken != token1 || builds.Load() != 1 {
		t.Fatalf("continuation page rebuilt or missed: got=%q token=%q builds=%d err=%v", got, hitToken, builds.Load(), err)
	}
	fresh, freshToken, _, err := proj.ReadOrCursor(ctx, source, "", "owner_rows", nil,
		func(v string) string { return v }, func(string) int { return 1 << 20 }, build("snap-2"))
	if err != nil || fresh != "snap-2" || freshToken != "" || builds.Load() != 2 {
		t.Fatalf("fresh page 1 must immediately see new state: fresh=%q token=%q builds=%d err=%v", fresh, freshToken, builds.Load(), err)
	}

	// Memory cap (< 6 MiB) and max entry count (4): insert 5 entries of 1.5 MiB each.
	for i := range 5 {
		tok := proj.PinCursor(ctx, source, "owner_rows", fmt.Sprintf("rev-%d", i), fmt.Sprintf("v-%d", i), 1536<<10)
		if tok == "" {
			t.Fatalf("pin %d returned empty token", i)
		}
		count, total := proj.CursorStats(now)
		if count > todolist.CursorSnapshotMaxEntries || total >= todolist.CursorSnapshotMaxBytes {
			t.Fatalf("pin %d exceeded bounds: count=%d total=%d", i, count, total)
		}
	}
	// Oversized snapshot (>= 6 MiB) is refused without corrupting existing entries.
	if oversized := proj.PinCursor(ctx, source, "owner_rows", "huge", "huge", todolist.CursorSnapshotMaxBytes); oversized != "" {
		t.Fatalf("oversized snapshot should not be pinned, got %q", oversized)
	}

	// After 30s TTL expiry, token1 misses and cleanly falls back to ReadMatching.
	now = now.Add(todolist.CursorSnapshotTTL)
	if count, total := proj.CursorStats(now); count != 0 || total != 0 {
		t.Fatalf("after TTL expiry: count=%d total=%d, want 0, 0", count, total)
	}
	fallback, fbToken, _, err := proj.ReadOrCursor(ctx, source, token1, "owner_rows", nil,
		func(v string) string { return v }, func(string) int { return 1 << 20 }, build("snap-after-expiry"))
	if err != nil || fallback != "snap-2" || fbToken != "" {
		t.Fatalf("expired cursor should fall back cleanly to cached live projection: got=%q token=%q err=%v", fallback, fbToken, err)
	}
}

func TestCursorSnapshotsPermissionIsolationAndRace(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	version := projectionVersion("v1")
	ownerSource := todolist.NewSource(&version, false, func() time.Time { return now }, func() todolist.Version {
		return todolist.NewVersion(1, 1, 1, "")
	})
	scopedSource := todolist.NewSource(&version, true, func() time.Time { return now }, func() todolist.Version {
		return todolist.NewVersion(1, 1, 1, "")
	})

	type item struct {
		label    string
		hasCards bool
	}
	var proj todolist.Projection[item]
	enCtx := i18n.With(t.Context(), i18n.En)
	jaCtx := i18n.With(t.Context(), i18n.Ja)

	token := proj.PinCursor(enCtx, ownerSource, "owner_rows", "r1", item{label: "owner-uncarded", hasCards: false}, 1024)
	if token == "" {
		t.Fatal("owner pin failed")
	}
	// Scoped reader must never read or pin into the shared cursor store.
	if _, ok := proj.ReadCursor(enCtx, scopedSource, token, "owner_rows", nil); ok {
		t.Fatal("scoped caller hit owner cursor snapshot")
	}
	if scopedTok := proj.PinCursor(enCtx, scopedSource, "owner_rows", "r-scoped", item{label: "scoped"}, 1024); scopedTok != "" {
		t.Fatalf("scoped caller pinned snapshot: %q", scopedTok)
	}
	// Different query scope or language must not hit.
	if _, ok := proj.ReadCursor(enCtx, ownerSource, token, "", nil); ok {
		t.Fatal("mismatched query scope hit owner cursor snapshot")
	}
	if _, ok := proj.ReadCursor(jaCtx, ownerSource, token, "owner_rows", nil); ok {
		t.Fatal("mismatched language hit owner cursor snapshot")
	}
	// Card requirement predicate rejects an uncarded snapshot when caller asks for cards.
	if _, ok := proj.ReadCursor(enCtx, ownerSource, token, "owner_rows", func(v item) bool { return v.hasCards }); ok {
		t.Fatal("carded read hit uncarded cursor snapshot")
	}
	// Non-card read hits the uncarded snapshot.
	if got, ok := proj.ReadCursor(enCtx, ownerSource, token, "owner_rows", func(item) bool { return true }); !ok || got.label != "owner-uncarded" {
		t.Fatalf("owner non-card read missed: got=%+v ok=%v", got, ok)
	}

	// Concurrent -race stress test across pins, lookups, and stats.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				tok := proj.PinCursor(enCtx, ownerSource, "owner_rows", fmt.Sprintf("g%d-%d", g, i%6), item{label: "v"}, 256<<10)
				_, _ = proj.ReadCursor(enCtx, ownerSource, tok, "owner_rows", nil)
				_, _ = proj.ReadCursor(enCtx, scopedSource, tok, "owner_rows", nil)
				_, _ = proj.CursorStats(now)
			}
		})
	}
	wg.Wait()
}

func TestRunInputsDigestNarrowsCoreTaskChurn(t *testing.T) {
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	actAt := base.Add(time.Second)
	s1 := proto.Session{
		MachineID:     "m1",
		SessionID:     "s1",
		State:         proto.StateWorking,
		Status:        proto.StatusWorking,
		StateSince:    base,
		UpdatedAt:     base.Add(2 * time.Second),
		Title:         "Run step 1",
		Activity:      "reading file A",
		ActivityAt:    &actAt,
		LastText:      "working on step 1",
		Rev:           10,
		ContextTokens: 12000,
		ContextWindow: 200000,
	}
	s2 := s1
	actAt2 := base.Add(15 * time.Second)
	s2.UpdatedAt = base.Add(20 * time.Second)
	s2.Title = "Run step 2"
	s2.Activity = "running tests"
	s2.ActivityAt = &actAt2
	s2.LastText = "working on step 2"
	s2.Rev = 99
	s2.ContextTokens = 65000

	taskCtx := todolist.WithTaskListDigest(t.Context())
	key := [2]string{"m1", "s1"}
	d1 := todolist.RunInputsDigest(taskCtx, map[[2]string]proto.Session{key: s1}, nil, nil)
	d2 := todolist.RunInputsDigest(taskCtx, map[[2]string]proto.Session{key: s2}, nil, nil)
	if fmt.Sprint(d1) != fmt.Sprint(d2) {
		t.Fatalf("Core task digest changed on live working churn:\n%#v\nvs\n%#v", d1, d2)
	}

	// Real state change must immediately differ.
	s3 := s2
	s3.State = proto.StateNeedsYou
	s3.PendingInteractions = 1
	d3 := todolist.RunInputsDigest(taskCtx, map[[2]string]proto.Session{key: s3}, nil, nil)
	if fmt.Sprint(d1) == fmt.Sprint(d3) {
		t.Fatal("Core task digest failed to detect state transition to needs_you")
	}

	// Stopped session UpdatedAt change must differ (idle since uses UpdatedAt).
	stopped1 := proto.Session{MachineID: "m1", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: base}
	stopped2 := stopped1
	stopped2.UpdatedAt = base.Add(time.Minute)
	if fmt.Sprint(todolist.RunInputsDigest(taskCtx, map[[2]string]proto.Session{key: stopped1}, nil, nil)) ==
		fmt.Sprint(todolist.RunInputsDigest(taskCtx, map[[2]string]proto.Session{key: stopped2}, nil, nil)) {
		t.Fatal("stopped session UpdatedAt change must invalidate Core task digest")
	}

	// Legacy /todos digest still observes Activity/LastText changes, while ignoring Rev/ContextTokens.
	l1 := todolist.RunInputsDigest(t.Context(), map[[2]string]proto.Session{key: s1}, nil, nil)
	l2 := todolist.RunInputsDigest(t.Context(), map[[2]string]proto.Session{key: s2}, nil, nil)
	if fmt.Sprint(l1) == fmt.Sprint(l2) {
		t.Fatal("legacy /todos digest must still observe Activity/LastText changes")
	}
	sTokenOnly := s1
	sTokenOnly.Rev = 500
	sTokenOnly.ContextTokens = 99999
	lTok := todolist.RunInputsDigest(t.Context(), map[[2]string]proto.Session{key: sTokenOnly}, nil, nil)
	if fmt.Sprint(l1) != fmt.Sprint(lTok) {
		t.Fatal("legacy /todos digest should ignore non-display Rev/ContextTokens churn")
	}
}

func TestOrderAgentsPreservesActiveAndReleasedOrder(t *testing.T) {
	type agent struct {
		name      string
		dismissed bool
		linked    time.Time
		released  *time.Time
	}
	t1 := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)
	got, hadDismissed := todolist.OrderAgentsWithDismissed([]agent{
		{name: "dismissed", dismissed: true, linked: t3},
		{name: "past-old", linked: t1, released: &t1},
		{name: "active-old", linked: t1},
		{name: "past-new", linked: t1, released: &t3},
		{name: "active-new", linked: t2},
	}, func(a agent) bool { return a.dismissed }, func(a agent) time.Time { return a.linked }, func(a agent) *time.Time { return a.released })
	if !hadDismissed {
		t.Fatal("hadDismissed = false, want true")
	}
	want := []string{"active-new", "active-old", "past-new", "past-old"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i, name := range want {
		if got[i].name != name {
			t.Fatalf("got[%d] = %q, want %q", i, got[i].name, name)
		}
	}
	if _, none := todolist.OrderAgentsWithDismissed([]agent{{name: "only", linked: t1}},
		func(a agent) bool { return a.dismissed }, func(a agent) time.Time { return a.linked }, func(a agent) *time.Time { return a.released }); none {
		t.Fatal("hadDismissed = true without dismissed rows")
	}
}

func TestLookupDismissedAgentsFallsBackToStore(t *testing.T) {
	type row struct {
		id     string
		had    bool
		closed bool
	}
	book := map[string]bool{"dismissed": true, "fresh": false, "closed": true}
	calls := 0
	lookup := func(id string) bool {
		calls++
		return book[id]
	}
	got := todolist.LookupDismissedAgents(
		[]row{{id: "flagged", had: true}, {id: "dismissed"}, {id: "fresh"}, {id: "closed", closed: true}, {id: "missing"}},
		func(r row) string { return r.id },
		func(r row) bool { return r.had },
		func(r row) bool { return !r.closed },
		lookup,
	)
	if !got[0] || !got[1] || got[2] || got[3] || got[4] {
		t.Fatalf("got = %v, want [true true false false false]", got)
	}
	if calls != 3 {
		t.Fatalf("lookup calls = %d, want 3 (skipping flagged and closed)", calls)
	}
	// When no row needs a fallback read, lookup is not called.
	calls = 0
	got = todolist.LookupDismissedAgents(
		[]row{{id: "flagged", had: true}, {id: "closed", closed: true}},
		func(r row) string { return r.id },
		func(r row) bool { return r.had },
		func(r row) bool { return !r.closed },
		lookup,
	)
	if calls != 0 || !got[0] || got[1] {
		t.Fatalf("no-lookup calls=%d got=%v, want 0 [true false]", calls, got)
	}
}
