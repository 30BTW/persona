package supervisequeue

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
)

type testQueueEntry struct {
	id        string
	tool      string
	priority  string
	text      string
	triedAt   time.Time
	withdrawn bool
}

func testEntryKey(m testQueueEntry) string    { return m.id }
func testEntryEqual(a, b testQueueEntry) bool { return a == b }
func testEntryPinned(m testQueueEntry) bool   { return !m.triedAt.IsZero() || m.withdrawn }
func testEntryTier(m testQueueEntry) int      { return relaypriority.QueueTier(m.tool, m.priority) }
func testEntrySameContent(a, b testQueueEntry) bool {
	a.triedAt, b.triedAt = time.Time{}, time.Time{}
	return a == b
}

func entryIDs(list []testQueueEntry) []string {
	out := make([]string, len(list))
	for i, m := range list {
		out[i] = m.id
	}
	return out
}

func TestMergeQueueSliceDoesNotRestoreSupersededContent(t *testing.T) {
	old := testQueueEntry{id: "same", tool: "supervise", text: "old report"}
	attempt := old
	attempt.triedAt = time.Unix(100, 0)
	current := old
	current.text = "new report"
	got := MergeQueueSlice([]testQueueEntry{old}, []testQueueEntry{attempt}, []testQueueEntry{current},
		testEntryKey, testEntryEqual, testEntrySameContent, testEntryPinned, true, testEntryTier, true)
	if !slices.Equal(got, []testQueueEntry{current}) {
		t.Fatalf("recording an attempt for old text replaced current queue content: %+v", got)
	}
}

func TestMergeQueueSlicePreservesPriorityFIFOAndNoLoss(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	sup1 := testQueueEntry{id: "sup-1", tool: "supervise", text: "s1"}
	sup2 := testQueueEntry{id: "sup-2", tool: "supervise", text: "s2"}
	sup3 := testQueueEntry{id: "sup-3", tool: "supervise", text: "s3"}
	sup4 := testQueueEntry{id: "sup-4", tool: "supervise", text: "s4"}
	urg1 := testQueueEntry{id: "urg-1", tool: "conversation_send", priority: relaypriority.Urgent, text: "u1"}
	urg2 := testQueueEntry{id: "urg-2", tool: "conversation_send", priority: relaypriority.Urgent, text: "u2"}
	p01 := testQueueEntry{id: "p0-1", tool: "conversation_send", priority: relaypriority.P0, text: "p1"}
	p02 := testQueueEntry{id: "p0-2", tool: "conversation_send", priority: relaypriority.P0, text: "p2"}

	cases := []struct {
		name          string
		base          []testQueueEntry
		target        []testQueueEntry
		fresh         []testQueueEntry
		pinTargetHead bool
		want          []string
	}{
		{
			name:   "concurrent p0 in target preempts concurrent supervision in fresh",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{p01, sup1, sup2},
			fresh:  []testQueueEntry{sup1, sup2, sup3},
			want:   []string{"p0-1", "sup-1", "sup-2", "sup-3"},
		},
		{
			name:   "p0 in fresh stays ahead of urgent in target",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{urg1, sup1, sup2},
			fresh:  []testQueueEntry{p01, sup1, sup2},
			want:   []string{"p0-1", "urg-1", "sup-1", "sup-2"},
		},
		{
			name:   "p0 in target jumps ahead of urgent in fresh",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{p01, sup1, sup2},
			fresh:  []testQueueEntry{urg1, sup1, sup2},
			want:   []string{"p0-1", "urg-1", "sup-1", "sup-2"},
		},
		{
			name:   "same-tier urgent messages keep fresh before target FIFO",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{urg2, sup1, sup2},
			fresh:  []testQueueEntry{urg1, sup1, sup2},
			want:   []string{"urg-1", "urg-2", "sup-1", "sup-2"},
		},
		{
			name:   "same-tier p0 messages keep FIFO ahead of urgent and supervision",
			base:   []testQueueEntry{urg1, sup1},
			target: []testQueueEntry{p02, urg1, sup1},
			fresh:  []testQueueEntry{p01, urg1, sup1},
			want:   []string{"p0-1", "p0-2", "urg-1", "sup-1"},
		},
		{
			name:   "duplicate key in target and fresh is not duplicated",
			base:   []testQueueEntry{sup1},
			target: []testQueueEntry{p01, sup1},
			fresh:  []testQueueEntry{p01, sup1, sup2},
			want:   []string{"p0-1", "sup-1", "sup-2"},
		},
		{
			name:   "head retirement in target preserves concurrent p0 in fresh",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{sup2},
			fresh:  []testQueueEntry{p01, sup1, sup2},
			want:   []string{"p0-1", "sup-2"},
		},
		{
			name:          "untried target head stays pinned for an active drain",
			base:          []testQueueEntry{sup1, sup2},
			target:        []testQueueEntry{sup1, p01, sup2},
			fresh:         []testQueueEntry{sup1, sup2, sup3},
			pinTargetHead: true,
			want:          []string{"sup-1", "p0-1", "sup-2", "sup-3"},
		},
		{
			name:   "target pins draining head with TriedAt while fresh adds p0",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{{id: "sup-1", tool: "supervise", text: "s1", triedAt: t0}, sup2},
			fresh:  []testQueueEntry{p01, sup1, sup2},
			want:   []string{"sup-1", "p0-1", "sup-2"},
		},
		{
			name:   "fresh pinned head stays at index 0 while target p0 moves to index 1",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{p01, sup1, sup2},
			fresh:  []testQueueEntry{{id: "sup-1", tool: "supervise", text: "s1", triedAt: t0}, sup2},
			want:   []string{"sup-1", "p0-1", "sup-2"},
		},
		{
			name:   "normal-only concurrent additions stay FIFO",
			base:   []testQueueEntry{sup1, sup2},
			target: []testQueueEntry{sup1, sup2, sup4},
			fresh:  []testQueueEntry{sup1, sup2, sup3},
			want:   []string{"sup-1", "sup-2", "sup-3", "sup-4"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeQueueSlice(
				tc.base, tc.target, tc.fresh,
				testEntryKey, testEntryEqual, testEntrySameContent, testEntryPinned, tc.pinTargetHead, testEntryTier, true,
			)
			if ids := entryIDs(got); !slices.Equal(ids, tc.want) {
				t.Fatalf("merged = %v, want %v", ids, tc.want)
			}
		})
	}
}
