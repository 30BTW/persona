package relay

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
)

type testQueueEntry struct {
	id       string
	tool     string
	priority string
	text     string
	triedAt  time.Time
}

func testEntryTier(m testQueueEntry) int { return relaypriority.QueueTier(m.tool, m.priority) }

func entryIDs(list []testQueueEntry) []string {
	out := make([]string, len(list))
	for i, m := range list {
		out[i] = m.id
	}
	return out
}

func TestInsertPreemptsBacklog(t *testing.T) {
	note1 := testQueueEntry{id: "note-1", tool: "notice", text: "routine check 1"}
	note2 := testQueueEntry{id: "note-2", tool: "notice", text: "routine check 2"}
	note3 := testQueueEntry{id: "note-3", tool: "notice", text: "routine check 3"}
	initial := []testQueueEntry{note1, note2, note3}
	snapshot := slices.Clone(initial)

	urg := testQueueEntry{id: "urg-1", tool: "conversation_send", priority: relaypriority.Urgent, text: "urgent order"}
	q := Insert(initial, urg, false, testEntryTier)
	if !slices.Equal(initial, snapshot) {
		t.Fatalf("input slice mutated in place: got %v, want %v", entryIDs(initial), entryIDs(snapshot))
	}
	if got, want := entryIDs(q), []string{"urg-1", "note-1", "note-2", "note-3"}; !slices.Equal(got, want) {
		t.Fatalf("after urgent insert = %v, want %v", got, want)
	}

	p0 := testQueueEntry{id: "p0-1", tool: "conversation_send", priority: relaypriority.P0, text: "p0 directive"}
	q = Insert(q, p0, false, testEntryTier)
	if got, want := entryIDs(q), []string{"p0-1", "urg-1", "note-1", "note-2", "note-3"}; !slices.Equal(got, want) {
		t.Fatalf("after p0 insert = %v, want %v", got, want)
	}

	// Pinning an in-flight head keeps index 0 intact while preempting the waiting backlog behind it.
	inFlight := []testQueueEntry{
		{id: "note-1", tool: "notice", triedAt: time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)},
		note2,
		note3,
	}
	qPinned := Insert(inFlight, p0, true, testEntryTier)
	if got, want := entryIDs(qPinned), []string{"note-1", "p0-1", "note-2", "note-3"}; !slices.Equal(got, want) {
		t.Fatalf("with pinned head = %v, want %v", got, want)
	}
}

func TestOrderAfterCoalescing(t *testing.T) {
	routine := testQueueEntry{id: "note-1", tool: "notice"}
	urgent := testQueueEntry{id: "urg-1", tool: "conversation_send", priority: relaypriority.Urgent}
	initial := []testQueueEntry{routine, urgent, {id: "note-2", tool: "notice"}}
	before := slices.Clone(initial)
	got := Order(initial, false, testEntryTier)
	if !slices.Equal(initial, before) {
		t.Fatalf("input slice mutated in place: got %v, want %v", entryIDs(initial), entryIDs(before))
	}
	if want := []string{"urg-1", "note-1", "note-2"}; !slices.Equal(entryIDs(got), want) {
		t.Fatalf("ordered queue = %v, want %v", entryIDs(got), want)
	}
}

func TestInsertStrictFIFOWithinPriorityAndDefaultNormal(t *testing.T) {
	var q []testQueueEntry
	inputs := []testQueueEntry{
		{id: "note-1", tool: "notice"},
		{id: "norm-1", tool: "conversation_send"},
		{id: "urg-1", tool: "conversation_send", priority: relaypriority.Urgent},
		{id: "note-2", tool: "notice"},
		{id: "p0-1", tool: "conversation_send", priority: relaypriority.P0},
		{id: "urg-2", tool: "conversation_send", priority: relaypriority.Urgent},
		{id: "p0-2", tool: "conversation_send", priority: relaypriority.P0},
		{id: "norm-2", tool: "conversation_send", priority: relaypriority.Normal},
		{id: "note-3", tool: "notice"},
	}
	for _, m := range inputs {
		q = Insert(q, m, false, testEntryTier)
	}
	want := []string{"p0-1", "p0-2", "urg-1", "urg-2", "note-1", "norm-1", "note-2", "norm-2", "note-3"}
	if got := entryIDs(q); !slices.Equal(got, want) {
		t.Fatalf("priority+FIFO order = %v, want %v", got, want)
	}

	// Without priority, order is strictly FIFO append.
	var normalOnly []testQueueEntry
	for _, m := range []testQueueEntry{
		{id: "note-1", tool: "notice"},
		{id: "norm-1", tool: "conversation_send"},
		{id: "notice-1", tool: "task_notice"},
		{id: "note-2", tool: "notice"},
	} {
		normalOnly = Insert(normalOnly, m, false, testEntryTier)
	}
	if got, wantNormal := entryIDs(normalOnly), []string{"note-1", "norm-1", "notice-1", "note-2"}; !slices.Equal(got, wantNormal) {
		t.Fatalf("normal-only FIFO = %v, want %v", got, wantNormal)
	}
}
