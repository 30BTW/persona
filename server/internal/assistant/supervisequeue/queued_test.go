package supervisequeue

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// letter is a queued message: tells is its signals, each "<task>:<key>", nil when it is not structured. A signal with the
// key "routine" is one.
type letter struct {
	id     string
	other  bool
	tells  []string
	struck bool
}

type letters struct{}

func (letters) Ours(m letter) bool                { return !m.other }
func (letters) Signals(m letter) ([]string, bool) { return slices.Clone(m.tells), m.tells != nil }
func (letters) Carrying(m letter, signals []string) letter {
	m.tells = signals
	return m
}
func (letters) Struck(m letter) bool { return m.struck }
func (letters) Strike(m letter, replay []string) letter {
	m.struck, m.tells = true, replay
	return m
}

func (m letter) String() string {
	out := m.id + "[" + strings.Join(m.tells, " ") + "]"
	if m.struck {
		out += "!"
	}
	return out
}

func routine(g string) bool { return strings.HasSuffix(g, ":routine") }

func task(g string) string { return g[:strings.Index(g, ":")] }

// taken asks w about queue, whose first sent messages may only be struck, and returns what is left of it.
func taken(w interface {
	Take(to string, m letter) (letter, bool)
	Strike(to string, m letter) (letter, bool)
}, to string, sent int, queue ...letter) (left string, changed int) {
	var out []string
	for i, m := range queue {
		if i < sent {
			struck, marked := w.Strike(to, m)
			if out = append(out, struck.String()); marked {
				changed++
			}
		} else if stays, ok := w.Take(to, m); ok {
			out = append(out, stays.String())
		} else {
			changed++
		}
	}
	return strings.Join(out, " "), changed
}

func queue() []letter {
	return []letter{
		{id: "going", tells: []string{"a:routine", "b:routine"}}, {id: "open", tells: []string{"a:routine", "a:done"}, struck: true},
		{id: "words", other: true}, {id: "routine", tells: []string{"a:routine"}}, {id: "mixed", tells: []string{"a:routine", "b:done"}}, {id: "old"},
	}
}

func TestSwitchedOffTakesEverythingBack(t *testing.T) {
	w := NewSwitchedOff[letter, string](letters{})
	left, changed := taken(w, "to", 3, queue()...)
	if want := "going[]! open[]! words[]"; left != want || changed != 5 {
		t.Errorf("left %q with %d changes, want %q", left, changed, want)
	}
	entries := map[string]string{"1": "a:done", "2": "b:routine"}
	if !w.Enter(entries) || len(entries) != 0 {
		t.Errorf("pending %v", entries)
	}
	if queued, pending := w.Taken(); queued != 3 || pending != 2 {
		t.Errorf("took %d messages and %d signals", queued, pending)
	}
	if left, _ := taken(w, "to", 0, letter{id: "words", other: true}); left != "words[]" {
		t.Errorf("another feature's message became %q", left)
	}
}

func TestOutcomesOnlyKeepsOutcomes(t *testing.T) {
	w := NewOutcomesOnly[letter](letters{}, routine)
	left, changed := taken(w, "to", 3, queue()...)
	if want := "going[]! open[a:done]! words[] mixed[a:routine b:done] old[]"; left != want || changed != 3 {
		t.Errorf("left %q with %d changes, want %q", left, changed, want)
	}
	if left, changed := taken(w, "open", 1, letter{id: "m", tells: []string{"a:done"}}); left != "m[a:done]" || changed != 0 {
		t.Errorf("an outcome on its way became %q", left)
	}
	taken(w, "empty", 0, letter{id: "words", other: true}, letter{id: "m", tells: []string{"a:routine"}})
	taken(w, "untouched", 0, letter{id: "words", other: true})
	if got := w.Emptied(); !slices.Equal(got, []string{"empty"}) {
		t.Errorf("emptied %v", got)
	}
	entries := map[string]string{"1": "a:done", "2": "b:routine"}
	if !w.Enter(entries) || len(entries) != 1 || w.Enter(entries) {
		t.Errorf("pending %v", entries)
	}
	if queued, pending := w.Taken(); queued != 2 || pending != 1 {
		t.Errorf("took %d messages and %d signals", queued, pending)
	}
}

func TestDroppedTellsTheRestAgain(t *testing.T) {
	pick := func(m letter) (out, rest []string, hit bool) {
		rest = []string{}
		for _, g := range m.tells {
			if task(g) == "a" {
				out, hit = append(out, g), true
			} else {
				rest = append(rest, g)
			}
		}
		return out, rest, hit
	}
	var replayed []string
	w := NewDropped(letters{}, pick, func(entries map[string]string, taken, regather []string) bool {
		replayed = slices.Concat(taken, []string{"|"}, regather)
		return true
	})
	left, changed := taken(w, "to", 3, queue()...)
	if want := "going[b:routine]! open[]! words[] old[]"; left != want || changed != 4 {
		t.Errorf("left %q with %d changes, want %q", left, changed, want)
	}
	if !w.Enter(nil) || strings.Join(replayed, " ") != "a:routine a:routine a:done a:routine a:routine | b:done" {
		t.Errorf("replayed %q", replayed)
	}
	if n, dropped, regather := w.Taken(); n != 2 || len(dropped) != 5 || !slices.Equal(regather, []string{"b:done"}) {
		t.Errorf("%d messages left, dropped %v, again %v", n, dropped, regather)
	}
	if NewDropped(letters{}, pick, nil).Enter(map[string]string{}) {
		t.Error("changed the pending signals without a replay")
	}
}

// transfer hands the tasks a to somebody else: its signals leave every queue but "new".
type transfer struct{}

func (transfer) ID(g string) string { return task(g) }
func (transfer) Meant(g string) (string, bool) {
	return strings.Replace(g, "a:", "a:new-", 1), task(g) == "a"
}
func (transfer) Leaves(to, g, _ string) bool   { return to != "new" && task(g) == "a" }
func (transfer) Stale(_ string, m letter) bool { return m.id == "stale" }
func (transfer) Merge(older, newer []string) []string {
	for _, g := range newer {
		older = slices.DeleteFunc(slices.Clone(older), func(o string) bool { return task(o) == task(g) })
		older = append(older, g)
	}
	return older
}

func TestReassignedMakesQueuedSignalsPending(t *testing.T) {
	w := NewReassigned(letters{}, transfer{}, []string{"f:1"}, map[string]string{"c": "c:live"})
	take := func(to string, queue ...letter) string {
		var left []string
		for _, m := range queue {
			if m, ok := w.Take(to, m); ok {
				left = append(left, m.String())
			}
		}
		return strings.Join(left, " ")
	}
	if got := take("old", letter{id: "words", other: true}, letter{id: "both", tells: []string{"a:1", "b:1"}}, letter{id: "only", tells: []string{"a:2"}}, letter{id: "stale"}, letter{id: "text"}); got != "words[] both[b:1] text[]" {
		t.Errorf("left %q", got)
	}
	if got := take("new", letter{id: "there", tells: []string{"a:3"}}); got != "there[a:new-3]" {
		t.Errorf("left %q for the new one", got)
	}
	entries := map[string]string{"b": "b:pending", "gone": "c:stored"}
	w.Enter(entries)
	if want := map[string]string{"a": "a:new-2", "b": "b:pending", "c": "c:live", "f": "f:1"}; !maps.Equal(entries, want) {
		t.Errorf("pending %v, want %v", entries, want)
	}
	w = NewReassigned(letters{}, transfer{}, nil, nil)
	take("old", letter{id: "m", tells: []string{"a:queued"}})
	entries = map[string]string{"a": "a:newer"}
	w.Enter(entries)
	if entries["a"] != "a:new-newer" {
		t.Errorf("the queued signal won over the pending one: %v", entries)
	}
	if moved, queued, pending := w.Changed(); !slices.Equal(moved, []string{"a:new-queued"}) || !slices.Equal(queued, moved) || !slices.Equal(pending, []string{"a:new-newer"}) {
		t.Errorf("changed %v, %v, %v", moved, queued, pending)
	}
}

func TestLocateRevisedMessage(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	q := []string{"a", "b", "c", "d"}
	for _, tc := range []struct {
		msg      string
		absorbed []string
		anywhere bool
		rest     string
		at       int
		ok       bool
	}{
		{"a", nil, false, "abcd", 0, true},
		{"a", []string{"b", "d"}, false, "ac", 0, true},
		{"a", []string{"x"}, false, "", 0, false},
		{"c", nil, false, "", 0, false},
		{"c", nil, true, "abcd", 2, true},
		{"x", nil, true, "", 0, false},
	} {
		rest, at, ok := Locate(q, tc.msg, tc.absorbed, tc.anywhere, same)
		if ok != tc.ok || ok && (strings.Join(rest, "") != tc.rest || at != tc.at) {
			t.Errorf("%s without %v: %v at %d, %v", tc.msg, tc.absorbed, rest, at, ok)
		}
	}
}

func TestUndeliveredLeavesOutWhatTheReceiverHas(t *testing.T) {
	signals := map[string][]string{"new": {"a:1", "b:1"}, "told": {"c:1", "d:1"}}
	moved := map[string]string{"new": "n", "told": "t"}
	has := func(known ...string) func(string, string) bool {
		return func(_, g string) bool { return slices.Contains(known, g) }
	}
	if left, ok := Undelivered(moved, signals, has("c:1", "d:1")); !ok || !maps.Equal(left, map[string]string{"new": "n"}) {
		t.Errorf("left %v, %v", left, ok)
	}
	if left, ok := Undelivered(moved, signals, has("a:1")); ok {
		t.Errorf("a message told in part goes out again: %v", left)
	}
}

func TestTellsOnlyStructuredSupervision(t *testing.T) {
	for m, want := range map[*letter]bool{{tells: []string{"a:1"}}: true, {tells: []string{}}: false, {}: false, {other: true, tells: []string{"a:1"}}: false} {
		if Tells(letters{}, *m) != want {
			t.Errorf("%v: %v", m, !want)
		}
	}
}
