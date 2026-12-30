package runtimereg_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

const watched = "session-1"

// asked is what attempt would send: ok is false when it counts no more.
func asked(t *testing.T, a runtimereg.Attempt, wantSince int, wantHistory string, wantOK bool) {
	t.Helper()
	since, history, ok := a.Request()
	if ok != wantOK || ok && (since != wantSince || history != wantHistory) {
		t.Fatalf("request = %d %q %v, want %d %q %v", since, history, ok, wantSince, wantHistory, wantOK)
	}
}

func TestWatchesFollowTheCursor(t *testing.T) {
	var w runtimereg.Watches
	w.Advance(watched, 9, "h", false)
	if _, ok := w.Watched(watched); ok || w.Cursor(watched) != 0 {
		t.Fatal("a push of an unwatched session made a watch")
	}
	w.Watch(1, watched, 20, "old", t.Context())
	for _, push := range []struct {
		name    string
		seq     int
		history string
		reset   bool
		want    int
	}{
		{"an older page", 5, "old", false, 20},
		{"no history named", 6, "", false, 20},
		{"new lines", 21, "old", false, 21},
		{"another history, shorter", 3, "new", false, 3},
		{"the same history from its start", 2, "new", true, 2},
	} {
		if w.Advance(watched, push.seq, push.history, push.reset); w.Cursor(watched) != push.want {
			t.Fatalf("after %s the cursor is %d, want %d", push.name, w.Cursor(watched), push.want)
		}
	}
	// Watched again from further back, the cursor stays; the request goes from where the caller said.
	a, _ := w.Watch(1, watched, 1, "", t.Context())
	asked(t, a, 1, "new", true)
	if w.Cursor(watched) != 2 {
		t.Fatalf("a second watch moved the cursor back to %d", w.Cursor(watched))
	}
}

// A new watch knows no history from before it, so the first push that names one counts, even when that is back.
func TestWatchHistoryLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name    string
		watched bool // when history h was pushed up to 20
		after   func(w *runtimereg.Watches) *runtimereg.Watches
	}{
		{"unwatched", true, func(w *runtimereg.Watches) *runtimereg.Watches { w.Unwatch(watched); return w }},
		{"another hub connection", true, func(w *runtimereg.Watches) *runtimereg.Watches { w.End(); return &runtimereg.Watches{} }},
		{"pushed before it was watched", false, func(w *runtimereg.Watches) *runtimereg.Watches { return w }},
	} {
		w := &runtimereg.Watches{}
		if tc.watched {
			w.Watch(1, watched, 20, "", t.Context())
		}
		w.Advance(watched, 20, "h", false)
		w = tc.after(w)
		w.Watch(1, watched, 20, "", t.Context())
		if w.Advance(watched, 5, "h", false); w.Cursor(watched) != 5 {
			t.Fatalf("%s: the new watch kept the old history: cursor %d, want 5", tc.name, w.Cursor(watched))
		}
	}
}

// The failure of an attempt that counts no more must not release the one that does: the next list would ask twice.
func TestWatchesStaleFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		newer func(w *runtimereg.Watches) (*runtimereg.Watches, int)
	}{
		{"watched again", func(w *runtimereg.Watches) (*runtimereg.Watches, int) {
			w.Watch(1, watched, 11, "", t.Context())
			return w, 1
		}},
		{"unwatched and watched again", func(w *runtimereg.Watches) (*runtimereg.Watches, int) {
			w.Unwatch(watched)
			w.Watch(1, watched, 12, "", t.Context())
			return w, 1
		}},
		{"its runtime connection left", func(w *runtimereg.Watches) (*runtimereg.Watches, int) {
			w.Left(1)
			w.Listed(2, watched)
			return w, 2
		}},
		{"another hub connection", func(w *runtimereg.Watches) (*runtimereg.Watches, int) {
			w.End()
			next := &runtimereg.Watches{}
			next.Watch(1, watched, 12, "", t.Context())
			return next, 1
		}},
	} {
		w := &runtimereg.Watches{}
		stale, _ := w.Watch(1, watched, 7, "", t.Context())
		now, serial := tc.newer(w)
		asked(t, stale, 0, "", false)
		stale.Failed()
		if _, due := now.Listed(serial, watched); due || !now.On(serial, watched) {
			t.Errorf("%s: the stale failure released the newer attempt", tc.name)
		}
	}
}

// Two runtime connections may be asked for one session at a time. What fails on one is made again there alone.
func TestWatchesFailureOnOneOfTwoConnections(t *testing.T) {
	var w runtimereg.Watches
	first, _ := w.Watch(1, watched, 7, "", t.Context())
	second, due := w.Listed(2, watched)
	if !due {
		t.Fatal("the second connection was not asked")
	}
	asked(t, first, 7, "", true)
	first.Failed()
	asked(t, second, 7, "", true)
	if _, due := w.Listed(2, watched); due || !w.On(2, watched) {
		t.Fatal("a failure on the first connection released the second one's request")
	}
	again, due := w.Listed(1, watched)
	if !due {
		t.Fatal("the first connection is not asked again")
	}
	asked(t, again, 7, "", true)
}

// The hub connection may go between a list and the moves it brings: nothing new is asked, and what was asked counts.
func TestWatchesMovedAfterTheHubConnectionWent(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	var w runtimereg.Watches
	a, _ := w.Watch(1, watched, 7, "", parent)
	cancel()
	if _, due := w.Moved(1, watched); due {
		t.Fatal("asked for a watch whose hub connection is gone")
	}
	asked(t, a, 7, "", true)
	if _, due := w.Listed(1, watched); due {
		t.Fatal("the next list asks for it after all")
	}
}

func TestWatchesAskOncePerConnection(t *testing.T) {
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for name, parent := range map[string]context.Context{"live": t.Context(), "gone": gone, "none": nil} {
		var w runtimereg.Watches
		if _, due := w.Listed(1, watched); due {
			t.Fatal("asked for a session nobody watches")
		}
		w.Watch(1, watched, 7, "h", parent)
		if _, due := w.Listed(1, watched); due {
			t.Errorf("parent %s: the same connection was asked again by its list", name)
		}
		// A new connection is asked from the cursor, whatever became of the watch's parent.
		a, due := w.Listed(2, watched)
		if !due {
			t.Fatalf("parent %s: a new connection was not asked", name)
		}
		asked(t, a, 7, "h", true)
		a.Failed()
		if again, due := w.Listed(2, watched); !due {
			t.Errorf("parent %s: a failed request was not made again", name)
		} else {
			asked(t, again, 7, "h", true)
		}
		// Moved content is asked for from its end, only while somebody is there to read it.
		moved, due := w.Moved(2, watched)
		if due != (name == "live") {
			t.Errorf("parent %s: moved content asked for = %v", name, due)
		}
		asked(t, moved, 0, "h", due)
		if live, ok := w.Watched(watched); !ok || (live != nil) != (name == "live") {
			t.Errorf("parent %s: watched = %v for %v", name, ok, live)
		}
	}
}

func TestWatchesShowLiveOfTheAskedConnection(t *testing.T) {
	thinking, writing := proto.SessionLive{Verb: "Thinking", At: "10:00"}, proto.SessionLive{Verb: "Writing"}
	later := thinking
	later.At = "10:01" // the same status, read again
	var w runtimereg.Watches
	if w.ShowLive(1, watched, thinking) {
		t.Fatal("showed the status of an unwatched session")
	}
	w.Watch(1, watched, 0, "", t.Context())
	if w.ShowLive(2, watched, thinking) {
		t.Fatal("showed the status of a connection that was not asked")
	}
	if !w.ShowLive(1, watched, thinking) || w.ShowLive(1, watched, later) || !w.ShowLive(1, watched, writing) {
		t.Fatal("a status is shown once, and a changed one again")
	}
	if w.EndLiveFrom(2, watched) || w.LiveFrom()[watched] != 1 {
		t.Fatal("another connection ended the status")
	}
	// The hub hears the end of a status it was shown, also after it stopped watching, and only once.
	if w.Unwatch(watched); !w.EndLive(watched) || w.EndLive(watched) || w.LiveFrom() != nil {
		t.Fatal("the end of a status is told once")
	}
}

// What still runs for a hub connection that ended changes nothing, and asks no runtime for anything.
func TestWatchesEnded(t *testing.T) {
	ended := &runtimereg.Watches{}
	a, _ := ended.Watch(1, watched, 7, "", t.Context())
	ended.End()
	asked(t, a, 0, "", false)
	for _, w := range []*runtimereg.Watches{ended, nil} {
		_, watching := w.Watch(1, watched, 7, "", t.Context())
		_, listed := w.Listed(2, watched)
		_, moved := w.Moved(2, watched)
		if watching || listed || moved || w.Unwatch(watched) || w.On(1, watched) || w.Cursor(watched) != 0 {
			t.Fatal("an ended book still takes watches")
		}
	}
}
