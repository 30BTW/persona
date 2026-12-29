package revision

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// testHost is the narrow root side the view book calls back into in package tests.
type testHost struct {
	active, running, loaded bool
	wakes                   []uint64
}

func (h *testHost) ViewActive() bool                                 { return h.active }
func (h *testHost) ViewRunning() bool                                { return h.running }
func (h *testHost) ViewLoaded() bool                                 { return h.loaded }
func (h *testHost) ViewSettle()                                      {}
func (h *testHost) ViewWake(seq uint64)                              { h.wakes = append(h.wakes, seq) }
func (h *testHost) ViewRecheckBatch(map[string]bool, uint64, uint64) {}

func newTestView(now time.Time) (*View, *testHost) {
	h := &testHost{active: true}
	v := &View{}
	v.now = func() time.Time { return now }
	v.after = func(time.Duration, func()) {}
	return v, h
}

// The clock checks the views at the earliest next_change_at, never sooner than a minute after its last check and
// never sleeping longer than an hour.
func TestViewWakeBounds(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	book := &Book{}
	arm := func(next map[string]time.Time, woke time.Time) time.Time {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.stopWakeLocked()
		v.next, v.woke = next, woke
		v.armWakeLocked(h)
		return v.wakeAt
	}
	soon := now.Add(10 * time.Minute)
	if at := arm(map[string]time.Time{"a": now.Add(3 * time.Hour), "b": soon}, time.Time{}); !at.Equal(soon) {
		t.Errorf("the earliest of two: %v, want %v", at, soon)
	}
	if at := arm(map[string]time.Time{"a": now.Add(24 * time.Hour)}, time.Time{}); !at.Equal(now.Add(WakeCap)) {
		t.Errorf("a far one: %v, want the cap %v", at, now.Add(WakeCap))
	}
	if at := arm(map[string]time.Time{"a": now}, now.Add(-10*time.Second)); !at.Equal(now.Add(50 * time.Second)) {
		t.Errorf("one due now, checked 10 s ago: %v, want a minute after that check", at)
	}
	if at := arm(nil, time.Time{}); !at.IsZero() {
		t.Errorf("nothing to change: a check at %v", at)
	}
	// One due before the to-dos are loaded is looked at again a minute later, not at once over and over.
	arm(map[string]time.Time{"a": now.Add(-time.Second)}, time.Time{})
	v.mu.Lock()
	seq := v.wakeSeq
	v.mu.Unlock()
	if _, _, _, _, ok := v.WakeDue(h, book, seq, false); ok {
		t.Fatal("the to-dos are not loaded yet: the due map must not be handed to a read")
	}
	v.mu.Lock()
	at := v.wakeAt
	v.mu.Unlock()
	if !at.Equal(now.Add(WakeEvery)) {
		t.Errorf("one due before the to-dos are loaded: a check at %v, want %v", at, now.Add(WakeEvery))
	}
}

// A check whose sequence was replaced does nothing, and a loaded check returns the due snapshot for the root to read
// without holding the view lock.
func TestViewWakeDueSequenceAndSnapshot(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	book := &Book{}
	v.mu.Lock()
	v.next = map[string]time.Time{"a": now.Add(-time.Second)}
	v.armWakeLocked(h)
	seq := v.wakeSeq
	v.mu.Unlock()

	if due, _, _, _, ok := v.WakeDue(h, book, seq+1, true); ok || due != nil {
		t.Fatalf("a stale sequence returned a batch: %+v ok=%v", due, ok)
	}
	due, gen, writes, at, ok := v.WakeDue(h, book, seq, true)
	if !ok || len(due) != 1 || !due["a"] {
		t.Fatalf("due snapshot = %+v ok=%v", due, ok)
	}
	if !at.Equal(now) || gen != 0 || writes != 0 {
		t.Fatalf("snapshot at=%v gen=%d writes=%d, want now/0/0", at, gen, writes)
	}
}

// Views worked out from to-dos read before a push or a write must not replace newer ones, nor be told.
func TestViewCommitSeenRefusesAStaleRead(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	later := now.Add(10 * time.Minute)
	classOf := func(phase assistantwire.TodoPhase) projection.Class {
		return projection.ClassOf(assistantwire.TodoSummary{Phase: phase})
	}
	listed := func(phase assistantwire.TodoPhase) map[string]ListedClass {
		return map[string]ListedClass{"a": NewListedClass(classOf(phase), [32]byte{}, time.Time{})}
	}
	commit := func(v *View, h *testHost, book *Book, gen, writes uint64, phase assistantwire.TodoPhase, failed bool) bool {
		return v.CommitSeen(h, book, gen, writes, listed(phase), map[string]time.Time{"a": later}, nil, failed, false, false)
	}
	for _, tc := range []struct {
		name   string
		stale  func(v *View, h *testHost, book *Book)
		failed bool
	}{
		{name: "a push went out", stale: func(v *View, h *testHost, _ *Book) { v.Pushed(h) }},
		{name: "a to-do was written", stale: func(_ *View, _ *testHost, book *Book) { book.Changed() }},
		{name: "the projection failed", stale: func(*View, *testHost, *Book) {}, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, h := newTestView(now)
			book := &Book{}
			gen, writes := v.Gen(), book.Writes()
			if commit(v, h, book, gen, writes, "working", false) {
				t.Fatal("the first views before Run starts are not a change")
			}
			tc.stale(v, h, book)
			if commit(v, h, book, gen, writes, "done", tc.failed) {
				t.Error("a refused read was told as a change")
			}
			if got := v.listed["a"].view; got != classOf("working") {
				t.Errorf("a refused read replaced the kept view: %+v", got)
			}
			if !commit(v, h, book, v.Gen(), book.Writes(), "done", false) && tc.name != "a push went out" {
				t.Error("a current read that differs was not told") // after a push the first views only fill what was told
			}
			if got := v.listed["a"].view; got != classOf("done") {
				t.Errorf("a current read was not kept: %+v", got)
			}
		})
	}
}

// recheckHost runs batch for each batch of changed machines the view hands out.
type recheckHost struct {
	*testHost
	batch func(machines map[string]bool)
}

func (h recheckHost) ViewRecheckBatch(machines map[string]bool, _, _ uint64) { h.batch(machines) }

// A change that settles while a recheck runs is checked once more by that recheck, never by a second one beside it.
func TestViewRecheckRunsAgainForAChangeMeanwhile(t *testing.T) {
	v, h := newTestView(time.Unix(1_800_000_000, 0).UTC())
	h.loaded = true
	book := &Book{}
	var batches []string
	running := false
	var host recheckHost
	host = recheckHost{h, func(machines map[string]bool) {
		if running {
			t.Fatal("two rechecks at once")
		}
		running = true
		defer func() { running = false }()
		for m := range machines {
			batches = append(batches, m)
		}
		if len(batches) == 1 {
			v.MarkMachine(host, "second")
			v.RunRecheck(host, book)
		}
	}}
	v.MarkMachine(host, "first")
	v.RunRecheck(host, book)
	if len(batches) != 2 || batches[0] != "first" || batches[1] != "second" {
		t.Fatalf("batches = %q", batches)
	}
}

// A list built before a run changed is stale while that change waits; one built after it is not.
func TestViewTaskFingerprintsKnowARunChange(t *testing.T) {
	v, h := newTestView(time.Unix(1_800_000_000, 0).UTC())
	book := &Book{}
	v.CommitSeen(h, book, v.Gen(), book.Writes(), map[string]ListedClass{}, nil, nil, false, false, false)
	before := v.Moves()
	v.MarkMachine(h, "box")
	if _, _, stale := v.TaskFingerprints(book, before); !stale {
		t.Error("a list from before the change reads as current")
	}
	if _, _, stale := v.TaskFingerprints(book, v.Moves()); stale {
		t.Error("a list from after the change reads as stale")
	}
}

// Counts worked out before a write are not committed as current.
func TestCommitViewSeesAWriteSince(t *testing.T) {
	book := &Book{}
	book.Changed()
	writes := book.Writes()
	book.CommitView(writes, func(unchanged bool) {
		if !unchanged {
			t.Error("no write since, and the counts are refused")
		}
	})
	book.Changed()
	book.CommitView(writes, func(unchanged bool) {
		if unchanged {
			t.Error("counts from before the last write are taken as current")
		}
	})
}

// A row outside the Core list has no fingerprint: neither it nor its deadline tells anything about that list.
func TestViewTaskFingerprintsSkipRowsOutsideTheCoreList(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	book := &Book{}
	past := now.Add(-time.Minute)
	v.CommitSeen(h, book, v.Gen(), book.Writes(), map[string]ListedClass{
		"personal": NewListedClass(projection.Class{}, [32]byte{}, past),
		"task":     NewListedClass(projection.Class{}, [32]byte{1}, time.Time{}),
	}, nil, nil, false, false, false)
	if rows, _, stale := v.TaskFingerprints(book, v.Moves()); len(rows) != 1 || rows[0] != ([32]byte{1}) || stale {
		t.Fatalf("fingerprints %v, stale %v", rows, stale)
	}
}

// Once the service stopped nothing sets a check going, and a check that waited is dropped.
func TestViewArmsNothingOnceStopped(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	book, timers := &Book{}, 0
	v.after = func(time.Duration, func()) { timers++ }
	see := func() {
		v.CommitSeen(h, book, v.Gen(), book.Writes(), nil, map[string]time.Time{"a": now.Add(time.Hour)}, nil, false, false, false)
	}
	see()
	if timers != 1 || v.wakeAt.IsZero() {
		t.Fatalf("%d timers, the clock's check at %v", timers, v.wakeAt)
	}
	h.active = false
	v.MarkMachine(h, "box")
	v.Differ(h)
	see()
	if timers != 1 || v.armed || !v.wakeAt.IsZero() || !v.woke.IsZero() {
		t.Fatalf("%d timers, armed %v, the clock's check at %v, last at %v", timers, v.armed, v.wakeAt, v.woke)
	}
}
