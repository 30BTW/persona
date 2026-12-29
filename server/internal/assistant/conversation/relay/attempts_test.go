package relay

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const gap = 30 * time.Second

func TestWait(t *testing.T) {
	msg := note{id: "a"}
	ago := func(d time.Duration) time.Time { return start.Add(-d) }
	for name, tc := range map[string]struct {
		before          func(a *Attempts[note])
		gate, gap, want time.Duration
	}{
		"never tried":                       {func(*Attempts[note]) {}, 0, gap, 0},
		"the receiver's gate, however long": {func(a *Attempts[note]) { a.Missed("to", "a", ago(0)) }, time.Second, gap, time.Second},
		"no gap":                            {func(a *Attempts[note]) { a.Missed("to", "a", ago(0)) }, time.Hour, 0, 0},
		"failed":                            {func(a *Attempts[note]) { a.Missed("to", "a", ago(10*time.Second)) }, 0, gap, 20 * time.Second},
		"another one failed":                {func(a *Attempts[note]) { a.Missed("to", "b", ago(0)) }, 0, gap, 0},
		"a longer wait":                     {func(a *Attempts[note]) { a.Missed("to", "a", ago(gap)); setIn(&a.backoff, "to", "a", 2*time.Minute) }, 0, gap, 90 * time.Second},
		"passed over: the receiver's time": {func(a *Attempts[note]) {
			setIn(&a.msgFailed, "to", "a", ago(0))
			a.ReceiverMissed("to", ago(gap))
			set(&a.passed, "to", msg)
		}, 0, gap, 0},
		"passed over, the receiver was well": {func(a *Attempts[note]) { setIn(&a.msgFailed, "to", "a", ago(0)); set(&a.passed, "to", msg) }, 0, gap, gap},
	} {
		var a Attempts[note]
		if tc.before(&a); a.wait("to", "a", msg, start, tc.gate, tc.gap) != tc.want {
			t.Errorf("%s: %v, want %v", name, a.wait("to", "a", msg, start, tc.gate, tc.gap), tc.want)
		}
	}
	var a Attempts[note]
	a.ReceiverMissed("to", ago(10*time.Second))
	if got := a.receiverWait("to", "never tried", start, gap); got != 20*time.Second {
		t.Errorf("the receiver waits %v", got)
	}
}

func TestDoubt(t *testing.T) {
	var a Attempts[note]
	if first := a.NoteDoubt("a", start); !first.Equal(start) || !a.NoteDoubt("a", start.Add(time.Hour)).Equal(start) {
		t.Fatal("the first try in doubt is what a line is looked for from")
	}
	doubts := a.Doubts()
	if delete(doubts, "a"); !a.InDoubt("a") {
		t.Fatal("Doubts lends the owner's own map")
	}
	a.Settled("a")
	if _, ok := a.Doubted("a"); ok || a.InDoubt("a") {
		t.Fatal("still in doubt")
	}
}

func TestRefused(t *testing.T) {
	var a Attempts[note]
	setIn(&a.backoff, "to", "a", gap)
	for i, step := range []struct {
		final  bool
		finals int
		ended  bool
	}{{false, 0, false}, {true, 1, false}, {true, 2, false}, {false, 0, true}, {false, 0, false}, {true, 1, false}} {
		if finals, ended, previous := a.refused("to", "a", step.final); finals != step.finals || ended != step.ended || previous != gap {
			t.Fatalf("step %d: %d in a row, ended %v, after %v; want %+v", i, finals, ended, previous, step)
		}
	}
}

// A receiver that refused until its old process's work is over: a list has to show the work before one without it is its end.
func TestAwaitWork(t *testing.T) {
	var a Attempts[note]
	if a.stillWorking("to") || a.workEnded("to") {
		t.Fatal("waits for nothing")
	}
	set(&a.working, "to", false)
	a.Missed("to", "a", start)
	if !a.workEnded("to") || !a.stillWorking("to") || a.workEnded("to") {
		t.Fatal("the work was seen, and then not")
	}
	if got := a.receiverWait("to", "a", start, gap); got != 0 {
		t.Fatalf("waits %v after the end of the work", got)
	}
	set(&a.working, "to", true)
	if a.HeadMissed("to", "a", note{id: "a"}, start, false, false); a.stillWorking("to") || !a.isPassed("to", note{id: "a"}) {
		t.Fatal("waits though it refused for another reason since")
	}
	if a.HeadMissed("to", "a", note{id: "a"}, start, true, true); a.workEnded("to") || a.receiverWait("to", "a", start, gap) != 0 {
		t.Fatal("a list showed the work, and one without it is its end")
	}
}

// What each change of a receiver forgets, and what it leaves.
func TestWhatIsForgotten(t *testing.T) {
	for name, tc := range map[string]struct {
		do   func(a *Attempts[note])
		left string
	}{
		"tried":           {func(a *Attempts[note]) { a.tried("to") }, "failed-a longer origin doubt"},
		"took it":         {func(a *Attempts[note]) { a.took("to", "a") }, "receiver passed work projected origin doubt"},
		"listed":          {func(a *Attempts[note]) { a.listed("to") }, "work origin doubt"},
		"woken":           {func(a *Attempts[note]) { a.Woken("to") }, "longer projected origin doubt"},
		"spoken":          {func(a *Attempts[note]) { a.Spoken("to") }, "receiver failed-a passed work projected origin doubt"},
		"cleared":         {func(a *Attempts[note]) { a.Cleared("to", false) }, "work projected origin doubt"},
		"cleared, empty":  {func(a *Attempts[note]) { a.Cleared("to", true) }, "work projected doubt"},
		"left the queue":  {func(a *Attempts[note]) { a.left("to", "a", false) }, "receiver passed work projected"},
		"of another chat": {func(a *Attempts[note]) { a.tried("b"); a.Cleared("b", true); a.listed("b") }, "receiver failed-a longer passed work projected origin doubt"},
	} {
		var a Attempts[note]
		a.Missed("to", "a", start)
		setIn(&a.backoff, "to", "a", time.Hour)
		set(&a.passed, "to", note{id: "a"})
		set(&a.working, "to", false)
		set(&a.projected, "to", true)
		setIn(&a.origins, "to", "a", true)
		a.NoteDoubt("a", start)
		tc.do(&a)
		left := ""
		for _, fact := range []struct {
			name string
			is   bool
		}{
			{"receiver", !a.failed["to"].IsZero()}, {"failed-a", !a.msgFailed["to"]["a"].IsZero()}, {"longer", a.backoff["to"]["a"] > 0}, {"passed", a.isPassed("to", note{id: "a"})},
			{"work", a.stillWorking("to")}, {"projected", a.projected["to"]}, {"origin", a.origins["to"]["a"]}, {"doubt", a.InDoubt("a")},
		} {
			if fact.is && left != "" {
				left += " "
			}
			if fact.is {
				left += fact.name
			}
		}
		if left != tc.left {
			t.Errorf("%s leaves %q, want %q", name, left, tc.left)
		}
	}
}

// The next process goes on where the last one was: a message in doubt is looked for before it is sent again, and what waited
// out a refusal waits on. What is older than the lease keeps, and what a list brings back, is not handed over.
func TestHandOver(t *testing.T) {
	old := start.Add(-48 * time.Hour)
	var a, b Attempts[note]
	a.doubted = map[string]time.Time{"doubt": start, "old doubt": old}
	a.failed = map[string]time.Time{"failed": start, "failed long ago": old}
	a.msgFailed = map[string]map[string]time.Time{"to": {"msg failed": start}, "long ago": {"msg": old}}
	a.backoff = map[string]map[string]time.Duration{"to": {"msg waits": time.Hour}}
	a.gone, a.finals = map[string]int{"gone": 2}, map[string]int{"final": 3}
	a.projected = map[string]bool{"projected": true}
	a.passed, a.working = map[string]note{"to": {id: "a"}}, map[string]bool{"to": true}
	a.origins = map[string]map[string]bool{"to": {"a": true}}
	cutoff := start.Add(-time.Hour)

	// Each under the name it is stored by, which older and newer processes read.
	raw, err := json.Marshal(a.Snapshot(cutoff, 10, 10))
	if want := `{"Doubted":{"doubt":"2026-01-02T03:04:05Z"},"Failed":{"failed":"2026-01-02T03:04:05Z"},"MsgFail":{"to":{"msg failed":"2026-01-02T03:04:05Z"}},` +
		`"MsgBack":{"to":{"msg waits":3600000000000}},"Gone":{"gone":2},"Perm":{"final":3},"Wait":{"projected":true}}`; err != nil || string(raw) != want {
		t.Fatalf("handed over %s, %v\nwant %s", raw, err, want)
	}
	var handed db.DeliveryTries
	if err := json.Unmarshal(raw, &handed); err != nil {
		t.Fatal(err)
	}
	b.NoteDoubt("own", start)
	b.Restore(handed, cutoff, 10, 10)
	want := Attempts[note]{
		doubted: map[string]time.Time{"doubt": start, "own": start}, failed: map[string]time.Time{"failed": start},
		msgFailed: map[string]map[string]time.Time{"to": {"msg failed": start}}, backoff: map[string]map[string]time.Duration{"to": {"msg waits": time.Hour}},
		gone: map[string]int{"gone": 2}, finals: map[string]int{"final": 3}, projected: map[string]bool{"projected": true},
	}
	if !reflect.DeepEqual(b, want) {
		t.Fatalf("restored %+v\nwant %+v", b, want)
	}
	// Times that got too old on the way are not taken in, and what was handed over is a copy.
	var late Attempts[note]
	if late.Restore(handed, start.Add(time.Minute), 10, 10); late.InDoubt("doubt") || len(late.failed)+len(late.msgFailed) != 0 {
		t.Fatalf("took in %+v", late)
	}
	snapshot := a.Snapshot(cutoff, 10, 10)
	a.Settled("doubt")
	a.backoff["to"]["msg waits"] = 0
	if snapshot.Doubted["doubt"].IsZero() || snapshot.MsgBack["to"]["msg waits"] != time.Hour {
		t.Fatal("the last process still changes what it handed over")
	}
	var many Attempts[note]
	for _, id := range []string{"a", "b", "c"} {
		many.NoteDoubt(id, start)
		many.Missed("to", id, start)
	}
	if few := many.Snapshot(cutoff, 2, 1); len(few.Doubted) != 2 || len(few.MsgFail["to"]) != 1 {
		t.Fatalf("handed over %d in doubt, %d of one receiver", len(few.Doubted), len(few.MsgFail["to"]))
	}
}
