package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// cutStore is one manager's Postgres, on connections of its own. cut runs at the moment the manager first takes quiet
// messages off their table; that write, and every later one, is to fail after it.
type cutStore struct {
	*repositorystore.Store
	cut  func()
	once sync.Once
	past atomic.Bool
	lost atomic.Pointer[error] // what the write past the cut answered
}

func (s *cutStore) DeleteRelayLaterItems(ctx context.Context, ids []int64, keys []string) error {
	if s.cut != nil {
		s.once.Do(s.cut)
	}
	err := s.Store.DeleteRelayLaterItems(ctx, ids, keys)
	if s.cut != nil {
		s.lost.CompareAndSwap(nil, &err)
		s.past.Store(true)
	}
	return err
}

func holdLease(t *testing.T, database *db.DB, holder string) {
	t.Helper()
	lease, err := database.TakeoverManagerWriterLease(context.Background(), holder, time.Minute)
	if err != nil {
		t.Error(err)
		return
	}
	database.SetWriterLease(lease)
}

// aheadClock is the relay's clock, ahead of the real one by the waits a test passes over.
type aheadClock struct{ ahead atomic.Int64 }

func (c *aheadClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func openWakeDatabase(t *testing.T) *db.DB {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(context.Background(), os.Getenv(dbtest.Env), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	return database
}

// wakeManager is a running manager process, with the startup recovery of its deferred wakes.
func wakeManager(t *testing.T, database *db.DB, clock *aheadClock, cut func(), sessions ...proto.Session) (*assistant.Service, *quietTestHub, *cutStore) {
	t.Helper()
	st, hub := &cutStore{Store: repositorystore.New(database), cut: cut}, &quietTestHub{sessions: sessions}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, RelayNow: clock.Now})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done; svc.Close() })
	return svc, hub, st
}

// A timed wake saves the queue first and takes the quiet message off its table after that. A manager that stops in
// between, or whose writer lease the next one takes then, leaves the message in both: the next one delivers it, and what
// is queued behind it, without another restart.
func TestTimedWakeCutBetweenItsSavesDoesNotBlockTheQueue(t *testing.T) {
	shortDeadlineFloor(t)
	for _, tc := range []struct {
		name, rows string
		handover   bool
	}{{"stopped/document", "", false}, {"stopped/rows", "1", false}, {"lease taken/document", "", true}, {"lease taken/rows", "1", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_RELAY_ROW_WRITES", tc.rows)
			database, clock := openWakeDatabase(t), &aheadClock{}
			if err := database.TruncateForTest(t.Context()); err != nil {
				t.Fatal(err)
			}
			stored := func() (kept, queued int) {
				items, _, err := database.LoadRelayLater(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				var doc struct {
					Queue map[string][]json.RawMessage `json:"queue"`
				}
				var row struct {
					Queue []json.RawMessage `json:"queue"`
				}
				for key, out := range map[string]any{testRelaySettingKey: &doc, testRelaySettingKey + ".conv:receiver": &row} {
					if _, err := database.Setting(context.Background(), key, out); err != nil {
						t.Fatal(err)
					}
				}
				return len(items), len(doc.Queue["receiver"]) + len(row.Queue)
			}
			old, next := openWakeDatabase(t), openWakeDatabase(t)
			cut := old.Close
			if tc.handover {
				holdLease(t, old, "old")
				cut = func() { holdLease(t, next, "next") }
			}
			first, _, st := wakeManager(t, old, clock, cut, deadlineIdleSession("sender"), deadlineWorkingSession("receiver"))
			deadlineToolSend(t, first, "sender", `{"id":"receiver","text":"woken once","wake_by":"100ms"}`)
			waitUntilDeadline(t, 15*time.Second, st.past.Load, "the manager to lose its second save")
			if err := *st.lost.Load(); err == nil || tc.handover && !errors.Is(err, db.ErrWriterLeaseLost) {
				t.Fatalf("the save past the cut answered %v", err)
			}
			if kept, queued := stored(); kept != 1 || queued != 1 {
				t.Fatalf("stopped with %d kept and %d queued, want the message in both", kept, queued)
			}

			// The receiver still works, so the wake is done again before the queue moves.
			second, hub, _ := wakeManager(t, next, clock, nil, deadlineIdleSession("sender"), deadlineWorkingSession("receiver"))
			waitUntilDeadline(t, 30*time.Second, func() bool { kept, _ := stored(); return kept == 0 }, "the wake after the restart")
			if _, err := second.QueueWake(t.Context(), "receiver", "sender", "Sender", "conversation_send", "", "queued behind", time.Now()); err != nil {
				t.Fatal(err)
			}
			idle := []proto.Session{deadlineIdleSession("sender"), deadlineIdleSession("receiver")}
			hub.mu.Lock()
			hub.sessions = idle
			hub.mu.Unlock()
			waitUntilDeadline(t, 20*time.Second, func() bool {
				clock.ahead.Add(int64(time.Second))
				second.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: idle}) // the receiver's turn is over
				_, queued := stored()
				return queued == 0 && hubSentContains(hub, "receiver", "queued behind")
			}, "the queue to empty, the message behind the wake delivered")
			if n := hubMarkerSendCount(hub, "receiver", "woken once"); n != 1 {
				t.Errorf("the woken message was sent %d times, want 1", n)
			}
		})
	}
}
