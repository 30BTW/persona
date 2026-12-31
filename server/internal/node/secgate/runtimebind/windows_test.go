package runtimebind

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	connA = 1
	connB = 2
)

func newWindows() *Windows {
	return New(func(id string) (string, string, bool) {
		parent, child, ok := strings.Cut(id, "@")
		return parent, child, ok && parent != "" && child != ""
	})
}

func rows(ids ...string) []proto.Session {
	out := make([]proto.Session, len(ids))
	for i, id := range ids {
		out[i].SessionID = id
	}
	return out
}

func wantPending(t *testing.T, w *Windows, want bool, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if got := w.Pending(id); got != want {
			t.Fatalf("Pending(%q) = %v, want %v", id, got, want)
		}
	}
}

// takes reports whether plain start s is given id, and whether it takes it back from a window.
func takes(w *Windows, s Start, id string, bound bool) (ok, back bool) {
	c, ok := w.CheckPlain(s, id, bound)
	return ok, c != Clearance{}
}

func TestReadonlyWindowSettled(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		w := newWindows()
		s := w.BeginReadonly(connA, nil, "known")
		w.Observe(connA, nil, rows("caught"))
		w.Observe(connA, nil, rows("caught"))
		wantPending(t, w, true, "known", "caught", "caught@child")
		w.Finish(s, accepted, "", "final", "second")
		wantPending(t, w, !accepted, "known", "caught", "final", "second", "known@child")
		if left := len(w.marks); accepted && left != 0 || len(w.open) != 0 {
			t.Fatalf("accepted=%v: %d marks and %d windows left", accepted, left, len(w.open))
		}
	}
}

// A runtime that connects again gets nothing back of what a start on its earlier connection may have made.
func TestFailedStartRestrictsWhatItCaughtAfterItsConnectionLeft(t *testing.T) {
	w := newWindows()
	ro := w.BeginReadonly(connA, nil)
	first := w.BeginPlain(connA, "caught")
	again := w.BeginPlain(connB, "caught")
	w.Observe(connA, nil, rows("caught"))
	w.Finish(ro, false)
	w.Left(connA)
	wantPending(t, w, true, "caught")
	for _, s := range []Start{first, again, w.BeginPlain(connB, "caught")} {
		if ok, _ := takes(w, s, "caught", false); ok {
			t.Fatal("a plain start took what a failed read-only start left")
		}
	}
}

func TestReadonlyWindowIgnoresSessionsAlreadyOwned(t *testing.T) {
	w := newWindows()
	s := w.BeginReadonly(connA, map[string]bool{"old": true, "predicted": true}, "predicted")
	if !s.AlreadyOwned("old") || s.AlreadyOwned("new") {
		t.Fatal("the start does not know what was owned before it")
	}
	w.Observe(connA, rows("old"), nil)
	w.Observe(connA, nil, rows("old", "predicted", "new"))
	w.Finish(s, false)
	wantPending(t, w, false, "old")
	wantPending(t, w, true, "predicted", "new")
}

func TestPlainStartTakesBackOnlyWhatAWindowCaughtByMistake(t *testing.T) {
	const id = "sid"
	tests := []struct {
		name     string
		run      func(w *Windows) Start
		bound    bool
		ok, back bool
	}{
		{name: "clean", run: func(w *Windows) Start { return w.BeginPlain(connA, id) }, ok: true},
		{name: "record restricts it", bound: true, run: func(w *Windows) Start { return w.BeginPlain(connA, id) }},
		{name: "caught after the plain start began", ok: true, back: true, run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil)
			s := w.BeginPlain(connA, id)
			w.Observe(connA, nil, rows(id))
			return s
		}},
		{name: "caught after it began, and the window failed since", ok: true, back: true, run: func(w *Windows) Start {
			ro := w.BeginReadonly(connA, nil)
			s := w.BeginPlain(connA, id)
			w.Observe(connA, nil, rows(id))
			w.Finish(ro, false)
			return s
		}},
		{name: "record restricts what a window caught", bound: true, run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil)
			s := w.BeginPlain(connA, id)
			w.Observe(connA, nil, rows(id))
			return s
		}},
		{name: "caught before the plain start began", run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil)
			w.Observe(connA, nil, rows(id))
			return w.BeginPlain(connA, id)
		}},
		{name: "no expected id", run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil)
			s := w.BeginPlain(connA, "")
			w.Observe(connA, nil, rows(id))
			return s
		}},
		{name: "another id was expected", run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil)
			s := w.BeginPlain(connA, "other")
			w.Observe(connA, nil, rows(id))
			return s
		}},
		{name: "another connection listed it first", run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil)
			w.BeginReadonly(connB, nil)
			s := w.BeginPlain(connB, id)
			w.Observe(connA, nil, rows(id))
			w.Observe(connB, nil, rows(id))
			return s
		}},
		{name: "the connection that listed it is gone", run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil)
			s := w.BeginPlain(connA, id)
			w.Observe(connA, nil, rows(id))
			w.Left(connA)
			return s
		}},
		{name: "a read-only start asked for it", run: func(w *Windows) Start {
			w.BeginReadonly(connA, nil, id)
			s := w.BeginPlain(connA, id)
			w.Observe(connA, nil, rows(id))
			return s
		}},
		{name: "a failed read-only start named it", run: func(w *Windows) Start {
			ro := w.BeginReadonly(connA, nil)
			s := w.BeginPlain(connA, id)
			w.Observe(connA, nil, rows(id))
			w.Finish(ro, false, id)
			return s
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWindows()
			s := tt.run(w)
			if ok, back := takes(w, s, id, tt.bound); ok != tt.ok || back != tt.back {
				t.Fatalf("taken = %v, back = %v; want %v, %v", ok, back, tt.ok, tt.back)
			}
			if !tt.back {
				return
			}
			c, _ := w.CheckPlain(s, id, false)
			w.Clear(c)
			wantPending(t, w, false, id)
		})
	}
}

func TestReadonlyStartRefusesWhatIsNotItsOwn(t *testing.T) {
	t.Run("shared by two windows until one is accepted", func(t *testing.T) {
		w := newWindows()
		first, second := w.BeginReadonly(connA, nil), w.BeginReadonly(connA, nil)
		w.Observe(connA, nil, rows("s"))
		if w.Refuses(first, "s") {
			t.Fatal("refused a session its own window caught")
		}
		w.Finish(first, true, "s")
		w.Finish(second, false)
		wantPending(t, w, false, "s")
	})
	t.Run("caught before the later window", func(t *testing.T) {
		w := newWindows()
		first := w.BeginReadonly(connA, nil)
		w.Observe(connA, nil, rows("s"))
		second := w.BeginReadonly(connA, nil)
		if w.Refuses(first, "s") || !w.Refuses(second, "s") {
			t.Fatal("the session belongs to the first window only")
		}
	})
	t.Run("left by a failed start", func(t *testing.T) {
		w := newWindows()
		first, second := w.BeginReadonly(connA, nil), w.BeginReadonly(connA, nil)
		w.Observe(connA, nil, rows("s"))
		w.Finish(first, false, "s")
		if !w.Refuses(second, "s") {
			t.Fatal("took what a failed start left")
		}
	})
	t.Run("another connection or prediction, a restricted parent, no id", func(t *testing.T) {
		w := newWindows()
		other := w.BeginReadonly(connB, nil, "asked")
		s := w.BeginReadonly(connA, nil, "mine")
		w.Observe(connB, nil, rows("b"))
		w.Observe(connA, nil, rows("b"))
		for _, id := range []string{"b", "asked", "asked@child", ""} {
			if !w.Refuses(s, id) {
				t.Errorf("took %q", id)
			}
		}
		if !w.Refuses(s, "mine", "asked") || w.Refuses(s, "mine", "mine", "") {
			t.Error("a start is refused for its parents, not for itself")
		}
		w.Finish(other, true, "b")
	})
}
