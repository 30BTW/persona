package fleetinventory

import (
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestReadDoesNotGrowMarks ensures read-only decoration never creates or prunes published marks or hook facts:
// only a complete publication prunes an absent session's mark and its hook.
func TestReadDoesNotGrowMarks(t *testing.T) {
	l := &SessionList{}
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	machine := "mac"

	changed := proto.Session{SessionID: "changed", Status: proto.StatusDone, State: proto.StateWorking}
	absent := proto.Session{SessionID: "absent", Status: proto.StatusIdle, State: proto.StateIdle}
	l.NoteHook(machine, "changed")
	l.NoteHook(machine, "absent")
	l.FillStateMarks(machine, []proto.Session{changed, absent}, now, fleetstate.FillPublishComplete(), nil)

	if n := markLen(l); n != 2 {
		t.Fatalf("published marks = %d, want 2", n)
	}

	// A read-only decoration of the changed row and a new row keeps the book untouched.
	newRow := proto.Session{SessionID: "new", Status: proto.StatusIdle, State: proto.StateIdle}
	l.FillStateMarks(machine, []proto.Session{changed, newRow}, now.Add(time.Minute), fleetstate.FillReadOnly(), nil)

	if n := markLen(l); n != 2 {
		t.Fatalf("read-only fill grew marks to %d, want 2", n)
	}
	if _, ok := l.Published(machine, "new"); ok {
		t.Fatal("read-only decoration created a mark for new")
	}
	if !l.HasHooks(machine, proto.Session{SessionID: "absent"}) {
		t.Fatal("read-only decoration cleared an absent hook")
	}
	mark, ok := l.Published(machine, "changed")
	if !ok || mark.State() != proto.StateWorking || !mark.At().Equal(now) {
		t.Fatalf("changed mark = %+v ok=%v, want the published time %v", mark, ok, now)
	}

	// A complete publication without absent prunes its mark and only that hook; a hook with no mark stays.
	l.NoteHook(machine, "unmarked")
	l.FillStateMarks(machine, []proto.Session{changed}, now.Add(2*time.Minute), fleetstate.FillPublishComplete(), nil)
	if _, ok := l.Published(machine, "absent"); ok {
		t.Fatal("complete publication kept the absent mark")
	}
	if l.HasHooks(machine, proto.Session{SessionID: "absent"}) {
		t.Fatal("complete publication did not clear the absent hook")
	}
	if !l.HasHooks(machine, proto.Session{SessionID: "unmarked"}) {
		t.Fatal("a hook without a mark was pruned")
	}
	if !l.HasHooks(machine, proto.Session{SessionID: "changed"}) {
		t.Fatal("a kept row lost its hook")
	}
}

func markLen(l *SessionList) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stateMarks.Len()
}

// TestSessionListPairsRowsAndConnection checks the Previous snapshot pairs its rows with the connection and is
// immutable after swap, while a concurrent reader always sees a consistent revision and connection.
func TestSessionListPairsRowsAndConnection(t *testing.T) {
	l := &SessionList{}
	if count, ok := l.Previous("mac").WorkingCount(); count != 0 || ok {
		t.Fatalf("zero Previous = (%d,%v), want (0,false)", count, ok)
	}

	// An observed empty table is a known snapshot.
	l.KeepObserved(Observe("mac", nil, time.Time{}, nil, Previous{}, false))
	if count, ok := l.Previous("mac").WorkingCount(); count != 0 || !ok {
		t.Fatalf("empty published Previous = (%d,%v), want (0,true)", count, ok)
	}

	firstConn := time.Unix(1, 0).UTC()
	first := []proto.Session{{SessionID: "s1", Status: proto.StatusWorking, Rev: 1}}
	l.KeepObserved(Observe("mac", first, firstConn, nil, l.Previous("mac"), false))
	old := l.Previous("mac")

	const intermediate = int64(100)
	intermediateChecked := make(chan struct{})
	var checkOnce sync.Once
	done := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-done:
				return
			default:
			}
			v := l.Previous("mac")
			p, ok := v.Lookup("s1")
			if !ok {
				t.Errorf("reader missed s1")
				return
			}
			_, rev, _, _ := p.LastObservation()
			if rev != v.Connection().Unix() {
				t.Errorf("reader saw rev=%d conn=%v", rev, v.Connection())
				return
			}
			if rev >= intermediate {
				checkOnce.Do(func() { close(intermediateChecked) })
			}
		}
	}()

	const n = 200
	for rev := int64(2); rev <= n; rev++ {
		conn := time.Unix(rev, 0).UTC()
		rows := []proto.Session{{SessionID: "s1", Status: proto.StatusWorking, Rev: rev}}
		l.KeepObserved(Observe("mac", rows, conn, nil, l.Previous("mac"), false))
		if rev == intermediate {
			select {
			case <-intermediateChecked:
			case <-time.After(5 * time.Second):
				t.Fatal("writer continued before the reader checked the intermediate revision")
			}
		}
	}
	close(done)
	<-readerDone

	// The earlier snapshot is unchanged, and another machine has no rows.
	p, ok := old.Lookup("s1")
	if !ok {
		t.Fatal("old snapshot lost s1")
	}
	if _, rev, _, _ := p.LastObservation(); rev != 1 {
		t.Fatalf("old snapshot rev = %d, want 1", rev)
	}
	if !old.Connection().Equal(firstConn) {
		t.Fatalf("old connection = %v, want %v", old.Connection(), firstConn)
	}
	if l.Previous("other").Len() != 0 {
		t.Fatal("another machine gained rows")
	}
}
