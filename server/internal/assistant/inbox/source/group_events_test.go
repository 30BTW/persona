package source

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func addGroupCandidate(book *ledger.Book, id, title string, at time.Time, done bool) {
	it := &record.InboxItem{ID: id, Title: title, Tier: record.TierFYI, Count: 1, UpdatedAt: at,
		Group: &assistantwire.InboxGroup{Connector: "lark", Thread: "chat:F1"}}
	if done {
		it.DoneAt = &at
	}
	ledgertest.Look(book).Items()[id] = it
}

func groupCandidateIDs(events []record.InboxItem) (ids []string) {
	for i := range events {
		ids = append(ids, events[i].ID)
	}
	return ids
}

// The events tool: the conversation's events only (not another chat whose id starts the same), open ones first,
// recent done ones included and old done ones excluded; a query narrows them.
func TestInboxGroupEvents(t *testing.T) {
	d, book := groupDesk()
	now := time.Now()
	long := now.Add(-4 * 24 * time.Hour)
	add := func(id, thread, title string, done *time.Time, at time.Time) {
		ledgertest.Look(book).Items()[id] = &record.InboxItem{ID: id, Title: title, UpdatedAt: at, DoneAt: done, Group: &assistantwire.InboxGroup{Connector: "lark", Thread: thread}}
	}
	add("a", "chat:F1", "Example a", nil, now.Add(-time.Hour))
	add("b", "chat:F1", "Example b", &now, now)
	add("c", "chat:F1", "Example c", &long, long)
	add("d", "chat:F10", "Example d", nil, now)
	add("e", "chat:F1#t1", "Example e", nil, now.Add(-2*time.Hour))
	for i := range 12 {
		add(fmt.Sprintf("x%d", i), "chat:F2", "Example", nil, now)
	}
	ids := func(evs []record.InboxItem) (out []string) {
		for _, e := range evs {
			out = append(out, e.ID)
		}
		return out
	}
	if got := ids(d.GroupEvents("lark", "chat:F1", "", nil)); !slices.Equal(got, []string{"a", "e", "b"}) {
		t.Fatalf("events %v", got)
	}
	if got := ids(d.GroupEvents("lark", "chat:F1", "Example b", nil)); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("query %v", got)
	}
	if got := d.GroupEvents("lark", "chat:F2", "", nil); len(got) != GroupOpenMax {
		t.Fatalf("%d listed", len(got))
	}
	if got := d.GroupEvents("github", "chat:F1", "", nil); len(got) != 0 {
		t.Fatalf("another connector's: %v", ids(got))
	}
}

// Open and recently done events have independent quotas. Each retained group is newest first, with all open events first.
func TestInboxGroupEventsIndependentQuotas(t *testing.T) {
	tests := []struct {
		name               string
		open, done         int
		wantOpen, wantDone int
	}{
		{name: "open events do not consume the done quota", open: 12, done: 4, wantOpen: GroupOpenMax, wantDone: 4},
		{name: "done events do not consume the open quota", open: 3, done: 9, wantOpen: 3, wantDone: GroupDoneMax},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, book := groupDesk()
			now := time.Now()
			add := func(prefix string, count int, done bool, start time.Time) []string {
				ids := make([]string, 0, count)
				for i := range count {
					id := fmt.Sprintf("%s-%02d", prefix, i)
					at := start.Add(-time.Duration(i) * time.Minute)
					addGroupCandidate(book, id, "Example", at, done)
					ids = append(ids, id)
				}
				return ids
			}
			open := add("open", tc.open, false, now)
			done := add("done", tc.done, true, now.Add(-time.Hour))
			want := slices.Clone(open[:tc.wantOpen])
			want = append(want, done[:tc.wantDone]...)

			got := d.GroupEvents("lark", "chat:F1", "", nil)
			if ids := groupCandidateIDs(got); !slices.Equal(ids, want) {
				t.Fatalf("candidates %v, want %v", ids, want)
			}
			for i, event := range got {
				if wantDone := i >= tc.wantOpen; (event.DoneAt != nil) != wantDone {
					t.Errorf("candidate %d %s: done %v, want %v", i, event.ID, (event.DoneAt != nil), wantDone)
				}
			}
		})
	}
}

// Equal activity times use the same id tie-break as NewerItem, so repeated candidate lists keep their exact order.
func TestInboxGroupEventsEqualActivityOrder(t *testing.T) {
	d, book := groupDesk()
	now := time.Now()
	for _, id := range []string{"open-a", "open-b"} {
		addGroupCandidate(book, id, "Example", now, false)
	}
	doneAt := now.Add(-time.Hour)
	for _, id := range []string{"done-a", "done-b"} {
		addGroupCandidate(book, id, "Example", doneAt, true)
	}
	want := []string{"open-b", "open-a", "done-b", "done-a"}
	for range 20 {
		if ids := groupCandidateIDs(d.GroupEvents("lark", "chat:F1", "", nil)); !slices.Equal(ids, want) {
			t.Fatalf("candidates %v, want the deterministic order %v", ids, want)
		}
	}
}

// Query filtering happens before either cap: newer non-matches take no slots, and both matching groups still truncate.
func TestInboxGroupEventsQueryPrecedesIndependentCaps(t *testing.T) {
	d, book := groupDesk()
	now := time.Now()
	wantOpen := make([]string, 0, GroupOpenMax)
	for i := 0; i < GroupOpenMax+2; i++ {
		id := fmt.Sprintf("open-%02d", i)
		title := "unrelated"
		if i > 0 {
			title = "needle open"
			if i <= GroupOpenMax {
				wantOpen = append(wantOpen, id)
			}
		}
		addGroupCandidate(book, id, title, now.Add(-time.Duration(i)*time.Minute), false)
	}
	wantDone := make([]string, 0, GroupDoneMax)
	for i := 0; i < GroupDoneMax+2; i++ {
		id := fmt.Sprintf("done-%02d", i)
		title := "unrelated"
		if i > 0 {
			title = "needle done"
			if i <= GroupDoneMax {
				wantDone = append(wantDone, id)
			}
		}
		addGroupCandidate(book, id, title, now.Add(-time.Hour-time.Duration(i)*time.Minute), true)
	}
	want := append(wantOpen, wantDone...)

	got := d.GroupEvents("lark", "chat:F1", "needle", nil)
	if ids := groupCandidateIDs(got); !slices.Equal(ids, want) {
		t.Fatalf("query candidates %v, want %v", ids, want)
	}
	var open, done int
	for _, event := range got {
		if event.DoneAt != nil {
			done++
		} else {
			open++
		}
	}
	if open != GroupOpenMax || done != GroupDoneMax {
		t.Fatalf("query retained %d open and %d done, want %d and %d", open, done, GroupOpenMax, GroupDoneMax)
	}
}

// Done noise and done stream events are not reopen candidates. Open events of the same shapes remain visible.
func TestInboxGroupEventsSkipsDoneStreams(t *testing.T) {
	d, book := groupDesk()
	now := time.Now()
	add := func(id string, done bool, tier string, count int) {
		it := &record.InboxItem{ID: id, UpdatedAt: now, Tier: tier, Count: count, Group: &assistantwire.InboxGroup{Connector: "lark", Thread: "chat:F1"}}
		if done {
			it.DoneAt = &now
		}
		ledgertest.Look(book).Items()[id] = it
	}
	add("done-noise", true, record.TierNoise, 1)
	add("done-large", true, record.TierFYI, GroupDoneCountMax)
	add("done-ok", true, record.TierFYI, GroupDoneCountMax-1)
	add("open-noise", false, record.TierNoise, 1)
	add("open-large", false, record.TierFYI, GroupDoneCountMax)
	got := map[string]bool{}
	for _, e := range d.GroupEvents("lark", "chat:F1", "", nil) {
		got[e.ID] = true
	}
	for _, id := range []string{"done-ok", "open-noise", "open-large"} {
		if !got[id] {
			t.Errorf("%s missing from %v", id, got)
		}
	}
	for _, id := range []string{"done-noise", "done-large"} {
		if got[id] {
			t.Errorf("%s should be excluded from %v", id, got)
		}
	}
}

// The events tool's quotas never hide an open event: ten open events stay ten when many done ones are eligible too, and
// the done side fills its own six slots from the newest eligible ones, not from slots the open side left over.
func TestInboxGroupEventsOpenQuotaSurvivesManyDone(t *testing.T) {
	d, book := groupDesk()
	now := time.Now()
	for i := range 10 {
		addGroupCandidate(book, fmt.Sprintf("open-%02d", i), "Example", now.Add(-time.Duration(i)*time.Minute), false)
	}
	for i := range 12 {
		at := now.Add(-24*time.Hour - time.Duration(i)*time.Minute)
		addGroupCandidate(book, fmt.Sprintf("done-%02d", i), "Example", at, true)
	}
	got := d.GroupEvents("lark", "chat:F1", "", nil)
	want := make([]string, 0, GroupOpenMax+GroupDoneMax)
	for i := range GroupOpenMax {
		want = append(want, fmt.Sprintf("open-%02d", i))
	}
	for i := range GroupDoneMax {
		want = append(want, fmt.Sprintf("done-%02d", i))
	}
	if ids := groupCandidateIDs(got); !slices.Equal(ids, want) {
		t.Fatalf("candidates %v, want %v", ids, want)
	}
}

// Only direct chats are exempt from the done-event count cap. Every other candidate filter still applies.
func TestInboxGroupEventsDoneDMCountCap(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		tier   string
		count  int
		done   bool
		merged bool
		want   bool
	}{
		{name: "done direct at cap", kind: kindDM, tier: record.TierFYI, count: GroupDoneCountMax, done: true, want: true},
		{name: "done direct above cap", kind: kindDM, tier: record.TierFYI, count: GroupDoneCountMax + 25, done: true, want: true},
		{name: "done group at cap", kind: record.KindGroup, tier: record.TierFYI, count: GroupDoneCountMax, done: true},
		{name: "done mention above cap", kind: record.KindMention, tier: record.TierFYI, count: GroupDoneCountMax + 25, done: true},
		{name: "done bot above cap", kind: "bot", tier: record.TierFYI, count: GroupDoneCountMax + 25, done: true},
		{name: "done unspecified kind above cap", tier: record.TierFYI, count: GroupDoneCountMax + 25, done: true},
		{name: "done direct noise above cap", kind: kindDM, tier: record.TierNoise, count: GroupDoneCountMax + 25, done: true},
		{name: "open direct above cap", kind: kindDM, tier: record.TierFYI, count: GroupDoneCountMax + 25, want: true},
		{name: "merged done direct above cap", kind: kindDM, tier: record.TierFYI, count: GroupDoneCountMax + 25, done: true, merged: true},
		{name: "merged open direct above cap", kind: kindDM, tier: record.TierFYI, count: GroupDoneCountMax + 25, merged: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, book := groupDesk()
			addGroupCandidate(book, "candidate", "Example", time.Now().Add(-time.Hour), tc.done)
			it := ledgertest.Look(book).Items()["candidate"]
			it.Kind, it.Tier, it.Count = tc.kind, tc.tier, tc.count
			if tc.merged {
				it.MergedInto = "survivor"
			}

			ids := groupCandidateIDs(d.GroupEvents("lark", "chat:F1", "", nil))
			if got := slices.Contains(ids, "candidate"); got != tc.want {
				t.Fatalf("candidate listed = %v, want %v; candidates %v", got, tc.want, ids)
			}
		})
	}
}

// High-count direct-chat events fill the existing independent done quota, without extending its window or size.
func TestInboxGroupEventsDoneDMCountCapKeepsLimits(t *testing.T) {
	d, book := groupDesk()
	now := time.Now()
	want := make([]string, 0, GroupOpenMax+GroupDoneMax)
	for i := 0; i < GroupOpenMax; i++ {
		id := fmt.Sprintf("open-%02d", i)
		addGroupCandidate(book, id, "Example", now.Add(-time.Duration(i)*time.Minute), false)
		it := ledgertest.Look(book).Items()[id]
		it.Kind, it.Count = kindDM, GroupDoneCountMax+i
		want = append(want, id)
	}
	for i := 0; i < GroupDoneMax+1; i++ {
		id := fmt.Sprintf("done-%02d", i)
		at := now.Add(-time.Hour - time.Duration(i)*time.Minute)
		addGroupCandidate(book, id, "Example", at, true)
		it := ledgertest.Look(book).Items()[id]
		it.Kind, it.Count = kindDM, GroupDoneCountMax+i
		if i < GroupDoneMax {
			want = append(want, id)
		}
	}
	addGroupCandidate(book, "stale", "Example", now, true)
	stale := ledgertest.Look(book).Items()["stale"]
	stale.Kind, stale.Count = kindDM, GroupDoneCountMax
	stale.UpdatedAt = now.Add(time.Minute) // Activity cannot retain an event whose filing is outside the window.
	doneAt := now.Add(-GroupDoneFor - time.Hour)
	stale.DoneAt = &doneAt

	got := groupCandidateIDs(d.GroupEvents("lark", "chat:F1", "", nil))
	if !slices.Equal(got, want) {
		t.Fatalf("candidates %v, want %v", got, want)
	}
}
