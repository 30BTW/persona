//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// newFlakySeenTest is newFleetTest on a store whose first SeenTimes fails, as a database that blipped while the
// manager started, with a finished session the user looked at after it finished (seen in the table at seen). The
// func is how many times SeenTimes was called.
func newFlakySeenTest(t *testing.T) (*fleetTest, func() int, time.Time) {
	t.Helper()
	ft := newFleetTest(t)
	seen := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	ft.st.seen[[2]string{"mac", "s1"}] = seen
	var mu sync.Mutex
	m, fails, calls := ft.st, 1, 0 // fails: SeenTimes calls still to fail
	st := &fleetOver{fleetMem: m,
		markSeen: func(context.Context, string, string, time.Time) error { return errors.New("write refused") },
		seenTimes: func(ctx context.Context) (map[[2]string]time.Time, error) {
			mu.Lock()
			calls++
			fail := fails > 0
			if fail {
				fails--
			}
			mu.Unlock()
			if fail {
				return nil, errors.New("connection refused")
			}
			return m.SeenTimes(ctx)
		}}
	ft.s = New(Options{Hub: ft.f, Store: func() Store { return st }, Logf: t.Logf, Devices: ft.d})
	ft.d.setSessions("mac", []proto.Session{{SessionID: "s1", Status: proto.StatusDone, UpdatedAt: seen.Add(-time.Minute)}})
	return ft, func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}, seen
}

func (ft *fleetTest) stateOf(machine, session string) string {
	ft.t.Helper()
	for _, s := range ft.lastList(machine) {
		if s.SessionID == session {
			return s.State
		}
	}
	ft.t.Fatalf("%s/%s not in the hub's list", machine, session)
	return ""
}

// startupSeenRows builds the seen first session and an unread finished session for startup tests.
func startupSeenRows(now time.Time) (seen, unread proto.Session) {
	seen = proto.Session{MachineID: "mac", SessionID: "s1", Title: "old done", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusDone, LastText: "old result", UpdatedAt: now.Add(-time.Minute), Assistant: true}
	unread = proto.Session{MachineID: "mac", SessionID: "s2", Title: "new done", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusDone, LastText: "unread result", UpdatedAt: now.Add(-30 * time.Second), Assistant: true}
	return seen, unread
}

// sendDoneTurn lists a working row followed by its done row and returns the done row.
func sendDoneTurn(ft *fleetTest, row proto.Session, text string, at time.Time) proto.Session {
	work := row
	work.Status = proto.StatusWorking
	work.LastText = text + " working"
	work.UpdatedAt = at
	ft.sessions("mac", work)
	done := row
	done.Status = proto.StatusDone
	done.LastText = text
	done.UpdatedAt = at.Add(time.Second)
	ft.sessions("mac", done)
	return done
}

// Seen times that could not be read when the manager started are read on the hub's next connection: the session
// the user had looked at is idle again, not unread until opened once more.
func TestSeenTimesReadAgainOnFleetUp(t *testing.T) {
	ft, seenCalls, seen := newFlakySeenTest(t)
	ft.s.FleetUp(context.Background())
	if got := ft.s.fleet.list.SeenAt("mac", "s1"); !got.IsZero() {
		t.Fatalf("seenAt after the failed read = %v", got)
	}
	if got := ft.stateOf("mac", "s1"); got != proto.StateUnread {
		t.Fatalf("state after the failed read = %q", got)
	}

	ft.s.FleetUp(context.Background())
	if got := ft.s.fleet.list.SeenAt("mac", "s1"); !got.Equal(seen) {
		t.Fatalf("seenAt = %v, want %v", got, seen)
	}
	if got := ft.stateOf("mac", "s1"); got != proto.StateIdle {
		t.Fatalf("state = %q, want idle", got)
	}

	ft.s.FleetUp(context.Background()) // read once they could be
	if n := seenCalls(); n != 2 {
		t.Fatalf("SeenTimes called %d times, want 2", n)
	}
}

// The expire loop's retry (retrySeen) reads them without a new connection to the hub, keeps a time marked
// meanwhile, and tells the hub the lists with the states it now knows.
func TestSeenTimesRetryKeepsMarkedMeanwhile(t *testing.T) {
	ft, _, seen := newFlakySeenTest(t)
	ft.s.FleetUp(context.Background())
	host := activityHost{ft.s}
	newer1 := ft.s.fleet.list.MarkRead(context.Background(), host, "mac", "s1", time.Time{})
	newer2 := ft.s.fleet.list.MarkRead(context.Background(), host, "mac", "s2", time.Time{})

	ft.s.retrySeen(context.Background())
	if got := ft.s.fleet.list.SeenAt("mac", "s1"); !got.Equal(newer1) || got.Equal(seen) {
		t.Fatalf("s1 seenAt = %v, want the newer %v", got, newer1)
	}
	if got := ft.s.fleet.list.SeenAt("mac", "s2"); !got.Equal(newer2) {
		t.Fatalf("s2 seenAt = %v, want %v", got, newer2)
	}
	if got := ft.stateOf("mac", "s1"); got != proto.StateIdle {
		t.Fatalf("state = %q, want idle", got)
	}
}

func TestSeenToldToTheRuntimesNode(t *testing.T) {
	for turn, want := range map[string]string{"": `{"session_id":"paseo-1"}`, "turn-2": `{"session_id":"paseo-1","runtime_read_turn":"turn-2"}`} {
		ft := newFleetTest(t)
		ft.d.setSessions("mac", []proto.Session{
			{SessionID: "paseo-1", Status: proto.StatusDone, SourceKind: proto.SourceRuntime, Hierarchy: &proto.SessionHierarchy{RuntimeReadTurn: turn}},
			{SessionID: "paseo-2", Status: proto.StatusIdle, SourceKind: proto.SourceRuntime},
			{SessionID: "11111111-2222-4333-8444-555555555555", Status: proto.StatusDone},
		})
		for _, id := range []string{"paseo-2", "11111111-2222-4333-8444-555555555555", "paseo-1"} {
			ft.s.markSeen(t.Context(), "mac", id)
		}
		waitFor(t, "the node told", func() bool { return len(ft.d.callsTo("mac", deviceSessionSeen)) == 1 })
		if got := string(ft.d.callsTo("mac", deviceSessionSeen)[0]); got != want {
			t.Fatalf("told %s", got)
		}
	}
}

// A cold start reads the receipts the previous process saved but replays no finished turn: the first list only
// decorates, and an already ended or idle row seen through the node entry after FleetUp starts no push. A turn that
// really runs afterwards pushes once.
func TestColdStartReadsReceiptsWithoutReplayingDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTest(t)
		endFleetQueue(t, ft.s)
		now := time.Now()
		doneRow, unreadDoneRow := startupSeenRows(now)
		ft.sessions("mac", doneRow, unreadDoneRow)
		if !ft.s.markSeen(context.Background(), "mac", "s1") {
			t.Fatal("markSeen returned false")
		}

		b := newFleetTestOn(t, ft.st)
		doneDelay(b, 50)
		b.d.setSessions("mac", []proto.Session{doneRow, unreadDoneRow})
		b.s.FleetUp(context.Background())

		published := b.lastList("mac")
		if len(published) != 2 || rowNamed(published, "s1") == nil || rowNamed(published, "s2") == nil {
			t.Fatalf("first restart list must contain both rows: %+v", published)
		}
		written := ft.st.seen[[2]string{"mac", "s1"}]
		if row := rowNamed(published, "s1"); row == nil || row.State != proto.StateIdle || !row.SeenAt.Equal(written) {
			t.Fatalf("s1 first row = %+v, want idle receipt %v", row, written)
		}
		if row := rowNamed(published, "s2"); row == nil || row.State != proto.StateUnread || !row.SeenAt.IsZero() {
			t.Fatalf("s2 first row = %+v, want unread without receipt", row)
		}

		// The same list arrives through the node entry after the cold start: no edge was followed across restart.
		b.s.NodeEvent("mac", "sessions.changed", mustJSON(map[string]any{"sessions": []proto.Session{doneRow, unreadDoneRow}}))
		if got := b.pushesOf(assistantwire.NotifyDone, 1, 300*time.Millisecond); len(got) != 0 {
			t.Fatalf("a cold-start row was replayed as a completion: %+v", got)
		}

		sendDoneTurn(b, unreadDoneRow, "fresh result", now.Add(time.Second))
		if got := b.pushesOf(assistantwire.NotifyDone, 1, 2*time.Second); len(got) != 1 ||
			got[0].SessionID != "s2" || got[0].Body != "fresh result" {
			t.Fatalf("fresh completion pushes = %+v", got)
		}
		if got := b.pushesOf(assistantwire.NotifyDone, 2, 200*time.Millisecond); len(got) != 1 {
			t.Fatalf("fresh completion pushed more than once: %+v", got)
		}
	})
}

// startupOrderStore runs during exactly the first engagement query; LoadEngagement does not hold the list lock while
// reading, so the test can drive a list from inside the query.
type startupOrderStore struct {
	*fleetMem
	fleetinventory.EngagementStore
	during func()
}

func (s *startupOrderStore) SessionEngagements(ctx context.Context) (map[[2]string]db.SessionEngagement, error) {
	during := s.during
	s.during = nil
	if during != nil {
		during()
	}
	return map[[2]string]db.SessionEngagement{}, nil
}

// TestSeenLoadedBeforeEngagementBlocksStartup ensures receipts load before engagement, so a list arriving during the
// engagement read already sees the receipt and cannot notify a seen completion.
func TestSeenLoadedBeforeEngagementBlocksStartup(t *testing.T) {
	st := &startupOrderStore{fleetMem: newFleetMem()}
	ft := newFleetTestOn(t, st)
	doneDelay(ft, 50)

	end := time.Now().Add(-time.Minute)
	seenAt := end.Add(time.Second)
	st.seen[[2]string{"mac", "s1"}] = seenAt
	doneRow, _ := startupSeenRows(time.Now())

	st.during = func() {
		sendDoneTurn(ft, doneRow, "old result", end)
		if got := ft.pushesOf(assistantwire.NotifyDone, 1, 400*time.Millisecond); len(got) != 0 {
			t.Fatalf("a seen completion pushed while engagement loaded: %+v", got)
		}
		if got := ft.stateOf("mac", "s1"); got != proto.StateIdle {
			t.Fatalf("state while engagement loaded = %q, want idle", got)
		}
	}
	ft.s.fleetStart(context.Background())
	if st.during != nil {
		t.Fatal("engagement query did not run the interleaved check")
	}

	sendDoneTurn(ft, doneRow, "new result", time.Now())
	got := ft.pushesOf(assistantwire.NotifyDone, 1, 2*time.Second)
	if len(got) != 1 || got[0].SessionID != "s1" || got[0].Body != "new result" {
		t.Fatalf("fresh completion pushes = %+v", got)
	}
}
