//go:build !node_shard || node_session

package node

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// hasGuestRoomID answers from an index of Sessions by GuestRoomID (#31687): every write path keeps it right, a lookup
// returns the record as it is now, and records without a room cost nothing per lookup.
func TestHasGuestRoomIDFollowsEveryWrite(t *testing.T) {
	s := newState()
	live := func(roomID string) (sessionState, bool) {
		t.Helper()
		v, ok := s.hasGuestRoomID(roomID)
		if ok && v.Guest != nil && len(v.Guest) == 0 && v.Launcher == "" {
			return sessionState{}, false // a revoked room's tombstone, not a live record
		}
		return v, ok
	}
	if _, ok := live("room-a"); ok {
		t.Fatal("empty state found room-a")
	}

	// put: a new record with a room, after a lookup built the index.
	s.put("agy-a", sessionState{Launcher: agyAgent, Cwd: "/tmp/a", GuestKind: guestMeeting, GuestRoomID: "room-a"})
	if v, ok := live("room-a"); !ok || v.Cwd != "/tmp/a" {
		t.Fatalf("after put: hasGuestRoomID(room-a) = %+v, %v", v, ok)
	}

	// update: the room moves to another id; the old one is gone.
	s.update("agy-a", func(v *sessionState) bool { v.GuestRoomID = "room-a2"; return true })
	if _, ok := live("room-a"); ok {
		t.Fatal("after update: room-a still found")
	}
	if _, ok := live("room-a2"); !ok {
		t.Fatal("after update: room-a2 not found")
	}

	// setUltracode / undoLaunchSwitch keep the room: the lookup returns the record as it is now.
	s.setUltracode("agy-a", ultracodeRecord{})
	if v, ok := live("room-a2"); !ok || v.Ultracode == nil {
		t.Fatalf("after setUltracode: hasGuestRoomID(room-a2) = %+v, %v; want the record with its ultracode", v, ok)
	}
	s.undoLaunchSwitch("agy-a", launchRestoreOf(sessionState{}), false, "agy-other")
	if v, ok := live("room-a2"); !ok || v.Launcher != "agy-other" {
		t.Fatalf("after undoLaunchSwitch: hasGuestRoomID(room-a2) = %+v, %v", v, ok)
	}

	// updateOrCreate, adoptSwitch and merge: new records with a room.
	s.updateOrCreate("agy-b", sessionState{Launcher: agyAgent, Cwd: "/tmp/b"}, func(v *sessionState) bool {
		v.GuestRoomID = "room-b"
		return true
	})
	s.adoptSwitch("agy-c", switchHandoff{record: sessionState{Launcher: agyAgent, Cwd: "/tmp/c", GuestRoomID: "room-c"}})
	s.merge(map[string]sessionState{"agy-d": {Launcher: agyAgent, Cwd: "/tmp/d", StartedAt: time.Now(), GuestRoomID: "room-d"}})
	for _, room := range []string{"room-b", "room-c", "room-d"} {
		if _, ok := live(room); !ok {
			t.Fatalf("%s not found", room)
		}
	}

	// delete and revokeGuestWithCwd: the live record is gone (what is left is the revoked room's tombstone).
	s.abandonStart("agy-b")
	s.RevokeGuest("agy-c", guestMeeting, "/tmp/c")
	for _, room := range []string{"room-b", "room-c"} {
		if _, ok := live(room); ok {
			t.Fatalf("%s still live after it was removed", room)
		}
		if v, ok := s.hasGuestRoomID(room); !ok || v.Guest == nil || len(v.Guest) != 0 {
			t.Fatalf("%s: hasGuestRoomID = %+v, %v; want the revoked room's tombstone", room, v, ok)
		}
	}
	if _, ok := live("room-d"); !ok {
		t.Fatal("room-d lost when other records were removed")
	}

	// A record without a room, written after the index was built, does not make one up.
	s.put("plain", sessionState{Launcher: agyAgent, Cwd: "/tmp/plain"})
	if _, ok := live("plain"); ok {
		t.Fatal("a record without GuestRoomID was found by its own id")
	}
}

// Two records naming one room: the lookup answers with the same one every time (the smaller id).
func TestHasGuestRoomIDSharedRoomIsStable(t *testing.T) {
	s := newState()
	s.put("agy-z", sessionState{Launcher: agyAgent, Cwd: "/tmp/z", GuestRoomID: "room"})
	s.put("agy-y", sessionState{Launcher: agyAgent, Cwd: "/tmp/y", GuestRoomID: "room"})
	for range 20 {
		s.update("agy-z", func(v *sessionState) bool { v.GuestRoomID = ""; return true })
		s.update("agy-z", func(v *sessionState) bool { v.GuestRoomID = "room"; return true })
		if v, ok := s.hasGuestRoomID("room"); !ok || v.Cwd != "/tmp/y" {
			t.Fatalf("hasGuestRoomID(room) = %+v, %v; want agy-y's record", v, ok)
		}
	}
}

// BenchmarkHasGuestRoomIDMiss is the lookup the session list makes for each of its sessions, on a node with a few
// thousand records (#31687: about 4,400 on the node that stalled).
func BenchmarkHasGuestRoomIDMiss(b *testing.B) {
	s := newState()
	for i := range 4400 {
		v := sessionState{Launcher: agyAgent, Cwd: fmt.Sprintf("/tmp/s%d", i), SegmentInputs: []string{"a", "b"}}
		if i%1000 == 0 {
			v.GuestRoomID = fmt.Sprintf("room-%d", i)
		}
		s.Sessions[fmt.Sprintf("agy-%d", i)] = v
	}
	b.ResetTimer()
	for i := range b.N {
		if _, ok := s.hasGuestRoomID(fmt.Sprintf("agy-%d", i%4400)); ok {
			b.Fatal("a session id was taken for a room")
		}
	}
}

func TestGuestRemovalSequence(t *testing.T) {
	id, otherID := "00000000-0000-4000-8000-000000000021", "00000000-0000-4000-8000-000000000022"
	// Explicit revocation sends an empty-list tombstone for a missing row and stamps it; the present-row shape is
	// covered by the runtime guard tests and kind/cwd rules by sessionexec/record tests.
	s, writes, sentID := newState(), 0, ""
	var sent sessionState
	s.persist = func(gotID string, v sessionState) { writes++; sentID, sent = gotID, v }
	s.RevokeGuest(id, "", "")
	if writes != 1 || sentID != id || sent.Guest == nil || len(sent.Guest) != 0 || sent.GuestKind != "revoked" || sent.StartedAt.IsZero() {
		t.Fatalf("missing-row revoke id=%q row=%+v writes=%d", sentID, sent, writes)
	}
	// Ordinary removal calls onDelete even when absent, persists nothing, never stamps a zero time or erases the
	// existing book; a provisional room is captured into the revoked-room tombstone.
	s2, deletes, persists := newState(), 0, 0
	s2.onDelete = func(string) { deletes++ }
	s2.persist = func(string, sessionState) { persists++ }
	s2.RevokeGuest("old", guestMeeting, "/prev")
	s2.Sessions[id] = sessionState{Launcher: agyAgent, Cwd: "/old"}
	s2.abandonStart("plain")
	s2.abandonStart(id)
	if deletes != 2 || persists != 1 {
		t.Fatalf("deletes=%d persists=%d, want 2 and 1", deletes, persists)
	}
	for rid, want := range map[string]bool{"old": true, id: false} {
		if _, ok := s2.revokedGuestKind(rid); ok != want {
			t.Fatalf("revokedGuestKind(%q)=%v, want %v", rid, ok, want)
		}
	}
	s2.reserveGuestRoom(otherID, "room-2")
	s2.abandonStart(otherID)
	if s2.provisionalGuestRoom(otherID) != "" || persists != 2 {
		t.Fatalf("provisional=%q persists=%d", s2.provisionalGuestRoom(otherID), persists)
	}
	if v, ok := s2.hasGuestRoomID("room-2"); !ok || v.Guest == nil || len(v.Guest) != 0 {
		t.Fatalf("provisional room not captured as revoked tombstone: %+v ok=%v", v, ok)
	}
	// Late writes and a late load cannot resurrect a locally revoked id; the load only supplements the book.
	s5 := newState()
	s5.RevokeGuest(id, guestMeeting, "")
	s5.updateOrCreate(id, sessionState{Launcher: agyAgent}, func(v *sessionState) bool { v.Launcher = agyAgent; return true })
	if s5.put(id, sessionState{Launcher: agyAgent, Guest: []string{"new"}}) {
		t.Fatal("put accepted a write over a revocation")
	}
	if _, ok := s5.get(id); ok {
		t.Fatal("a late write resurrected a revoked id")
	}
	s5.merge(map[string]sessionState{id: {Guest: []string{}, GuestKind: "meeting", Cwd: "/loaded"}})
	if _, ok := s5.get(id); ok {
		t.Fatal("load resurrected a locally revoked id")
	}
	if kind, cwd, ok := s5.revokedGuestInfo(id); !ok || kind != guestMeeting || cwd != "/loaded" {
		t.Fatalf("loaded revocation info = %q,%q,%v", kind, cwd, ok)
	}
}
func TestGuestRevokeCannotRaceWithOccupancy(t *testing.T) {
	for range 200 {
		s := newState()
		s.Sessions["00000000-0000-4000-8000-000000000025"] = sessionState{Launcher: agyAgent, Guest: []string{"m"}, GuestKind: guestMeeting}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); s.RevokeGuest("00000000-0000-4000-8000-000000000025", guestMeeting, "") }()
		go func() {
			defer wg.Done()
			s.updateOrCreate("00000000-0000-4000-8000-000000000025", sessionState{Launcher: agyAgent}, func(v *sessionState) bool { v.Launcher = agyAgent; return true })
		}()
		wg.Wait()
		_, revoked := s.revokedGuestKind("00000000-0000-4000-8000-000000000025")
		if st, live := s.get("00000000-0000-4000-8000-000000000025"); live || !revoked {
			t.Fatalf("occupancy=%+v live=%v revoked=%v", st, live, revoked)
		}
	}
}

// visitorProcessBarrier runs noteVisitorProcesses with a first run that blocks until released and a second round
// started while the first is inside runsIn, so the caller can assert serialization and the second round's final value.
func visitorProcessBarrier(t *testing.T, s *stateFile, firstReturn, next string, mutate func()) string {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan struct{})
	secondDone := make(chan struct{})
	var calls atomic.Int32
	var runsIn func(id, kept string) string
	runsIn = func(id, kept string) string {
		if calls.Add(1) == 1 {
			close(entered)
			// The runtime is asked outside the record lock: both must be free in this callback.
			if !s.persistMu.TryLock() {
				t.Error("persistMu held while runsIn ran")
			} else {
				s.persistMu.Unlock()
			}
			if !s.mu.TryLock() {
				t.Error("record mu held while runsIn ran")
			} else {
				s.mu.Unlock()
			}
			if mutate != nil {
				mutate()
			}
			go func() {
				defer close(secondDone)
				s.noteVisitorProcesses(runsIn)
			}()
			select {
			case <-secondDone:
				t.Error("second round entered while the first was in runsIn")
			case <-time.After(100 * time.Millisecond):
			}
			<-release
			return firstReturn
		}
		if kept != firstReturn {
			t.Errorf("the second round starts from %q, want the first round's %q", kept, firstReturn)
		}
		return next
	}
	go func() {
		defer close(firstDone)
		s.noteVisitorProcesses(runsIn)
	}()
	<-entered
	close(release)
	<-firstDone
	<-secondDone
	st, _ := s.get("visitor")
	return st.VisitorProcess
}

// The latest listing wins across two interleaved rounds.
func TestVisitorProcessRefreshInterleave(t *testing.T) {
	for _, c := range []struct{ name, kept, first, next string }{
		{"empty", "", "1", ""},
		{"first-empty", "1", "", "1"},
		{"numbered", "1", "2", "3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newState()
			s.put("visitor", sessionState{Visitor: true, VisitorProcess: c.kept})
			got := visitorProcessBarrier(t, s, c.first, c.next, func() {
				s.update("visitor", func(st *sessionState) bool { st.VisitorProcess = c.kept; return true })
			})
			if got != c.next {
				t.Fatalf("final=%q, want the second round's value %q", got, c.next)
			}
		})
	}
}

// A single round that lists empty while another writer stores 4 must keep 4; removing the in-lock comparison fails it.
func TestVisitorProcessEmptyListingKeepsConcurrentValue(t *testing.T) {
	s := newState()
	s.put("visitor", sessionState{Visitor: true, VisitorProcess: "1"})
	s.noteVisitorProcesses(func(id, _ string) string {
		s.update(id, func(st *sessionState) bool { st.VisitorProcess = "4"; return true })
		return ""
	})
	if st, _ := s.get("visitor"); st.VisitorProcess != "4" {
		t.Fatalf("empty listing overwrote the concurrent value with %q, want 4", st.VisitorProcess)
	}
}

// Claiming the same id from concurrent starts succeeds once under the record lock, and a revoked id cannot be claimed.
func TestVisitorClaimRecheckUnderLock(t *testing.T) {
	const id = "visitor-claim"
	s := newState()
	before := map[string]bool{}
	const n = 8
	s.persistMu.Lock() // every claim is under way before the first may write
	var wg sync.WaitGroup
	var won atomic.Int32
	for range n {
		wg.Go(func() {
			if err := s.claimVisitor(id, before, "pi-web", "/tmp", "", "", time.Time{}); err == nil {
				won.Add(1)
			}
		})
	}
	time.Sleep(50 * time.Millisecond) // sleep-ok: a claim that checks before waiting for the lock has checked by now
	s.persistMu.Unlock()
	wg.Wait()
	if got := won.Load(); got != 1 {
		t.Fatalf("claims won=%d, want exactly 1", got)
	}

	revoked := newState()
	revoked.RevokeGuest(id, guestVisitor, "")
	if err := revoked.claimVisitor(id, map[string]bool{}, "", "", "", "", time.Time{}); !errors.Is(err, nodekit.ErrVisitorMismatch) {
		t.Fatalf("revoked claim err=%v, want ErrVisitorMismatch", err)
	}
	if _, ok := revoked.get(id); ok {
		t.Fatal("revoked visitor id was resurrected by claim")
	}
}

// A conflict on the first resolved id must accumulate across the second resolution and reject the start even though
// the second id alone would be unconflicted; both writes still run.
func TestVisitorMarkConflictAccumulatesAcrossResolve(t *testing.T) {
	s := newState()
	const existing = "existing"
	s.put(existing, sessionState{Launcher: "claude", Visitor: false})
	var calls atomic.Int32
	resolve := func(id string) string {
		if calls.Add(1) == 1 {
			return existing
		}
		return "new-id"
	}
	conflict := s.noteVisitorStart("asked", "/tmp", "codex", map[string]bool{existing: true}, resolve)
	if !conflict {
		t.Fatal("want accumulated conflict from the first write")
	}
	if calls.Load() != 2 {
		t.Fatalf("resolve called %d times, want both writes", calls.Load())
	}
	if _, ok := s.get("new-id"); !ok {
		t.Fatal("the second resolved id was not written")
	}
	if st, _ := s.get(existing); st.Visitor {
		t.Fatal("the conflicted existing row was marked visitor")
	}
}
