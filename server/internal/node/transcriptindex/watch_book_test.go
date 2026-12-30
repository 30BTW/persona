package transcriptindex

import "testing"

func TestWatchBookLifecycle(t *testing.T) {
	type watch struct{ id string }
	var book WatchBook[*watch]

	a, b := &watch{id: "a"}, &watch{id: "b"}
	book.SetActive("a", a)
	book.SetWaiting("b", b)
	if !book.HasActiveOrWaiting("a") || !book.HasActiveOrWaiting("b") {
		t.Fatal("active and pending watches were not found")
	}
	if got := book.ActiveValue("a"); got != a {
		t.Fatalf("active watch = %p, want %p", got, a)
	}
	if got := book.WaitingValue("b"); got != b {
		t.Fatalf("waiting watch = %p, want %p", got, b)
	}

	if book.StartPump() != true {
		t.Fatal("first pump start was not accepted")
	}
	if book.StartPump() != false {
		t.Fatal("pump started twice")
	}

	watches, running := book.PumpSnapshot()
	if !running || len(watches) != 1 || watches[0] != a {
		t.Fatalf("pump snapshot = %v, running=%v", watches, running)
	}
	book.DeleteActiveIf("a", b)
	if book.ActiveLen() != 1 {
		t.Fatal("a different pointer deleted the active watch")
	}

	active, waiting := book.Remove("a")
	if active != a || waiting != nil {
		t.Fatalf("Remove = (%v, %v), want (%v, nil)", active, waiting, a)
	}
	watches, running = book.PumpSnapshot()
	if running || watches != nil {
		t.Fatalf("empty pump snapshot = %v, running=%v", watches, running)
	}
	book.DeleteWaitingIf("b", a)
	if book.WaitingLen() != 1 {
		t.Fatal("a different pointer deleted the pending watch")
	}
	book.DeleteWaitingIf("b", b)
	if book.WaitingLen() != 0 {
		t.Fatal("pending watch remained")
	}
}

func TestWatchBookSnapshotsAndReplaceAreCopies(t *testing.T) {
	var book WatchBook[*int]
	first, second := 1, 2
	book.ReplaceActive(map[string]*int{"a": &first})
	book.ReplaceWaiting(map[string]*int{"b": &second})

	active := book.ActiveSnapshot()
	active["c"] = &second
	if book.ActiveLen() != 1 {
		t.Fatal("active snapshot mutation changed the book")
	}
	waiting := map[string]*int{"d": &first}
	book.ReplaceWaiting(waiting)
	waiting["e"] = &second
	if book.WaitingLen() != 1 {
		t.Fatal("replacement map aliased the book")
	}
}

func TestWatchBookActiveMatchesOrWaiting(t *testing.T) {
	var book WatchBook[*int]
	first, second := 1, 2
	book.SetActive("a", &first)
	book.SetWaiting("b", &second)
	if !book.ActiveMatchesOrWaiting("a", &first) {
		t.Fatal("active pointer did not match")
	}
	if book.ActiveMatchesOrWaiting("a", &second) {
		t.Fatal("different active pointer matched")
	}
	if !book.ActiveMatchesOrWaiting("b", &second) {
		t.Fatal("waiting pointer did not match")
	}
	book.SetWaiting("a", &second)
	if book.ActiveMatchesOrWaiting("a", &second) {
		t.Fatal("waiting pointer matched while another active watch existed")
	}
}
