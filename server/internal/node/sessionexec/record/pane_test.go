package record

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// changing calls during while the pane book turns a pane over to another session.
type changing struct {
	noGrants
	during func()
}

func (c changing) RebindPane(string, string, string) { c.during() }

// Who finds the thread in the pane finds what its record allows: the two change under the record lock.
func TestAThreadIsNotInItsPaneBeforeItsRecord(t *testing.T) {
	s := testStore(map[string]wireRow{"wait-1": {Launcher: "codex", Cwd: "/w", Pane: "w1:p1", DispatchReadonly: true}})
	var book panes.PaneBook
	w := panes.NewWait("wait-1", "w1:p1", "/w", time.Time{}, false, "")
	book.AddWait(noGrants{}, w, "")
	readonly := make(chan bool, 1)
	grants := changing{during: func() {
		if s.mu.TryLock() {
			s.mu.Unlock()
			t.Error("the pane is turned over while the records can be read")
		}
		go func() { v, _ := s.stored("thread"); readonly <- v.DispatchReadonly }()
	}}
	if !s.PromoteWait(w, "thread", func(promote func(*panes.PaneBook, panes.GrantStore, time.Time)) { promote(&book, grants, time.Now()) }) {
		t.Fatal("the wait was not promoted")
	}
	if !<-readonly {
		t.Error("a reader found the thread without what its start restricts")
	}
}

// The records one placement changes are saved one after the other, with the records free to read and no other write
// between them.
func TestPlacementWritesKeepTheirOrder(t *testing.T) {
	start := wireRow{Launcher: "omp", Pane: "w1:p1", DispatchReadonly: true}
	for name, tc := range map[string]struct {
		do   func(s *Store)
		want []string
	}{
		"bind": {func(s *Store) {
			s.RecordBinding("known", "w1:p2", func(record func(time.Time)) string { record(time.Now()); return "" })
		}, []string{"known"}},
		"move": {func(s *Store) { s.RecordPaneMove("known", "w1:p1", time.Now, placedAt("known", "w1:p1"), "wait-1") }, []string{"known", "wait-1"}},
		"transfer": {func(s *Store) {
			s.TransferPaneStart("known", "w1:p1", "wait-1", true, time.Now, placedAt("known", "w1:p1"))
		}, []string{"known", "wait-1"}},
		"promotion": {func(s *Store) {
			var book panes.PaneBook
			w := panes.NewWait("wait-1", "w1:p1", "", time.Time{}, false, "")
			book.AddWait(noGrants{}, w, "")
			s.PromoteWait(w, "thread", func(promote func(*panes.PaneBook, panes.GrantStore, time.Time)) {
				promote(&book, noGrants{}, time.Now())
			})
		}, []string{"thread", "wait-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(map[string]wireRow{"known": {Launcher: "omp"}, "wait-1": start})
			var saved []string
			s.Connect(func(id string, _ Saved) {
				saved = append(saved, id)
				if s.persistMu.TryLock() {
					s.persistMu.Unlock()
					t.Errorf("another write can come before %s is saved", id)
				}
				if !s.mu.TryLock() {
					t.Fatalf("the records cannot be read while %s is saved", id)
				}
				s.mu.Unlock()
			}, nil)
			if tc.do(s); !slices.Equal(saved, tc.want) {
				t.Errorf("saved %q, want %q", saved, tc.want)
			}
		})
	}
}

// A scan that names the session of a start's pane, and hands over the record of a placeholder, can do so right after the
// start has looked the id up. The placeholder does not get the pane back: a restart could bind the pane to it again.
func TestAStartsRecordDoesNotBringThePlaceholderBack(t *testing.T) {
	const pane, fallback = "w1:p2", "omp-w1-p2"
	s, moved := testStore(map[string]wireRow{fallback: {Launcher: "omp", Pane: pane}}), make(chan bool, 1)
	move := func() {
		moved <- s.TransferPaneStart("real", pane, fallback, true, time.Now, placedAt("real", pane), fallback)
	}
	s.startTerminal(fallback, func(id string) string {
		if s.persistMu.TryLock() { // the scan can write before the start does
			s.persistMu.Unlock()
			move()
		} else {
			go move()
		}
		return id
	}, NewStartPlace(recordwire.StartHost{Pane: pane, Adopted: true}, nil, nil), decodeRow(wireRow{Launcher: "omp", DispatchReadonly: true}), nil)
	handed := <-moved
	real, _ := s.stored("real")
	if left, _ := s.stored(fallback); !handed || left.Pane != "" || s.Panes()[pane] != "real" || !real.DispatchReadonly {
		t.Fatalf("handed over %v; %s keeps %q, restored as %s, readonly %v", handed, fallback, left.Pane, s.Panes()[pane], real.DispatchReadonly)
	}
}
