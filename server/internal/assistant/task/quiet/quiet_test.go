package quiet

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func ref(machine, sid string) assistantwire.SessionRef {
	return assistantwire.SessionRef{MachineID: machine, SessionID: sid}
}

func TestStopAttemptOwnsOnlyItsMark(t *testing.T) {
	q := &Book{}
	stretch := time.Now()

	first := q.NoteStop("box", "s1", stretch)
	second := q.NoteStop("box", "s1", stretch)
	if !second.After(first) {
		t.Fatalf("two attempts share a time: %v %v", first, second)
	}
	// The first attempt failing takes back only its own mark; the later attempt stays.
	q.ForgetAttempt("box", "s1", first)
	q.Ended("box", "s1", time.Now())
	got, ok := q.StopFor("box", "s1", stretch)
	if !ok || !got.Equal(second) {
		t.Fatalf("lost later stop: got %v,%v want %v", got, ok, second)
	}
	// Consuming the found attempt spends it; a second read finds nothing.
	q.ForgetAttempt("box", "s1", second)
	if _, ok := q.StopFor("box", "s1", stretch); ok {
		t.Fatal("the stop was found again after it was consumed")
	}
}

func TestStopWindow(t *testing.T) {
	q := &Book{}
	q.stops = map[assistantwire.SessionRef]stopMark{}
	a := time.Now().Add(-time.Minute)

	seed := func(at, ended time.Time, stretch time.Time) {
		q.stops[ref("box", "s1")] = stopMark{at: at, stretch: stretch, ended: ended}
	}
	find := func(stretch time.Time) (time.Time, bool) {
		return q.StopFor("box", "s1", stretch)
	}

	// An end heard long after the Stop is not its interrupted turn's.
	old := time.Now().Add(-30 * time.Minute)
	seed(old, old.Add(stopCounts+time.Second), a)
	if _, ok := find(a); ok {
		t.Fatal("an end outside the stop window was matched")
	}

	// An end in time still matches however late it is looked at.
	seed(old, old.Add(time.Second), a)
	if _, ok := find(a); !ok {
		t.Fatal("an end inside the stop window was not matched")
	}

	// Another stretch of work is not this Stop's.
	seed(old, old.Add(time.Second), a)
	if _, ok := find(a.Add(time.Minute)); ok {
		t.Fatal("a stop of another stretch matched")
	}

	// A Stop kept past its time is let go.
	expired := time.Now().Add(-stopKeep - time.Minute)
	seed(expired, expired.Add(time.Second), a)
	if _, ok := find(a); ok {
		t.Fatal("an expired stop was matched")
	}
	if _, present := q.stops[ref("box", "s1")]; present {
		t.Fatal("an expired stop was kept after lookup")
	}

	// An end not yet heard is not matched.
	seed(time.Now(), time.Time{}, a)
	if _, ok := find(a); ok {
		t.Fatal("a stop with no heard end matched")
	}
}

// seedExpiryBook puts an expired and a fresh verdict and Stop in the book without running any lookup or prune first,
// so the caller's own operation is what must remove the expired entries.
func seedExpiryBook(now time.Time) *Book {
	q := &Book{}
	oldMark := now.Add(-QuietMarkKeep - time.Hour)
	oldStop := now.Add(-stopKeep - time.Minute)
	q.marks = map[assistantwire.SessionRef]QuietMark{
		ref("mac", "old"):   {RowAt: RowAt{seen: oldMark}, kind: proto.TurnErrorNoOutput, at: oldMark},
		ref("mac", "fresh"): {RowAt: RowAt{seen: now}, kind: proto.TurnErrorNoOutput, at: now},
	}
	q.stops = map[assistantwire.SessionRef]stopMark{
		ref("mac", "old"):   {at: oldStop, stretch: oldStop, ended: oldStop},
		ref("mac", "fresh"): {at: now, stretch: now, ended: now},
	}
	return q
}

// TestLookupExpiryDropsOldEntries covers the read paths: expired verdicts and Stops are present before the lookup and
// the lookup itself removes them, while the fresh ones remain.
func TestLookupExpiryDropsOldEntries(t *testing.T) {
	now := time.Now()
	q := seedExpiryBook(now)

	got := q.ForMachine("mac")
	if len(got) != 1 {
		t.Fatalf("expired verdict kept on lookup: %+v", got)
	}
	if _, expired := got["old"]; expired {
		t.Fatal("the expired verdict was returned")
	}
	if _, ok := q.StopFor("mac", "old", now.Add(-stopKeep-time.Minute)); ok {
		t.Fatal("an expired stop was found on lookup")
	}
	if _, ok := q.stops[ref("mac", "old")]; ok {
		t.Fatal("the expired stop was kept after lookup")
	}
	if _, ok := q.stops[ref("mac", "fresh")]; !ok {
		t.Fatal("the fresh stop was removed by lookup")
	}
}

// TestPruneExpiryKeepsFreshEntries is the real sweep: no lookup ran first, so Prune itself has deletable expired data.
func TestPruneExpiryKeepsFreshEntries(t *testing.T) {
	now := time.Now()
	q := seedExpiryBook(now)

	changed := q.Prune(now, QuietMarkKeep, "", nil)
	if changed["mac"] != true {
		t.Fatalf("Prune did not report the machine whose verdict expired: %+v", changed)
	}
	if _, ok := q.marks[ref("mac", "old")]; ok {
		t.Fatal("the expired mark survived Prune")
	}
	if _, ok := q.marks[ref("mac", "fresh")]; !ok {
		t.Fatal("the fresh mark was pruned")
	}
	if _, ok := q.stops[ref("mac", "old")]; ok {
		t.Fatal("the expired stop survived Prune")
	}
	if _, ok := q.stops[ref("mac", "fresh")]; !ok {
		t.Fatal("the fresh stop was pruned")
	}
}

// TestPruneGoneDropsSessionsAbsentFromList is the device-list path: the missing session's verdict and Stop exist before
// the list arrives, and only those absent from the current list are removed. A failed list read changes nothing.
func TestPruneGoneDropsSessionsAbsentFromList(t *testing.T) {
	now := time.Now()
	q := seedExpiryBook(now)
	q.marks[ref("mac", "gone")] = QuietMark{RowAt: RowAt{seen: now}, kind: proto.TurnErrorNoOutput, at: now}
	q.stops[ref("mac", "gone")] = stopMark{at: now, stretch: now, ended: now}

	list := func(ok bool, listed ...string) func(string, func(proto.Session) bool) bool {
		return func(machine string, seen func(proto.Session) bool) bool {
			if machine != "mac" {
				return false
			}
			for _, sid := range listed {
				seen(proto.Session{SessionID: sid})
			}
			return ok
		}
	}

	// The list read fails: nothing is pruned on a stale copy.
	q.PruneGone("mac", QuietMarkKeep, list(false, "fresh"))
	if _, ok := q.marks[ref("mac", "gone")]; !ok {
		t.Fatal("a failed device-list read removed a verdict")
	}
	if _, ok := q.stops[ref("mac", "gone")]; !ok {
		t.Fatal("a failed device-list read removed a Stop")
	}

	q.PruneGone("mac", QuietMarkKeep, list(true, "fresh"))
	if _, ok := q.marks[ref("mac", "gone")]; ok {
		t.Fatal("a session absent from the device list kept its verdict")
	}
	if _, ok := q.stops[ref("mac", "gone")]; ok {
		t.Fatal("a session absent from the device list kept its Stop")
	}
	if _, ok := q.marks[ref("mac", "fresh")]; !ok {
		t.Fatal("a listed session's verdict was pruned")
	}
	if _, ok := q.stops[ref("mac", "fresh")]; !ok {
		t.Fatal("a listed session's Stop was pruned")
	}

	// An empty listing removes the machine's entries, still present before the prune.
	q.PruneGone("mac", QuietMarkKeep, list(true))
	if len(q.marks) != 0 || len(q.stops) != 0 {
		t.Fatalf("an empty listing did not clear the machine: marks=%v stops=%v", q.marks, q.stops)
	}
}

func TestRowHolds(t *testing.T) {
	at := time.Now()
	m := RowAt{seen: at, textKnown: true}
	for _, c := range []struct {
		name string
		row  proto.Session
		want bool
	}{
		{"the same row", proto.Session{UpdatedAt: at}, true},
		{"its time read a moment late", proto.Session{UpdatedAt: at.Add(time.Second)}, true},
		{"an older row", proto.Session{UpdatedAt: at.Add(-time.Second)}, false},
		{"later", proto.Session{UpdatedAt: at.Add(QuietSlack + time.Second)}, false},
		{"a next turn's words", proto.Session{UpdatedAt: at.Add(time.Second), LastText: "好了"}, false},
	} {
		if got := m.Holds(c.row); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	withRev := RowAt{rev: 5, seen: at}
	if !withRev.Holds(proto.Session{Rev: 5, UpdatedAt: at.Add(time.Hour)}) ||
		withRev.Holds(proto.Session{Rev: 6, UpdatedAt: at}) {
		t.Error("a row with a Rev is the verdict's by its Rev alone")
	}
}
