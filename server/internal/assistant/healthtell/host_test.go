package healthtell

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is Tell Health's Host in its tests: the platform's fake (its store is a tellStore), the assistant's
// computer, which conversations are still open in Health, and what the delivery sent, started and told.
type fakeHost struct {
	*platformtest.FakeBase
	mu       sync.Mutex
	machine  string
	open     map[string]bool // machine/session -> still there and the Health space's
	startErr error
	listed   bool   // a failed start still shows its conversation in Health
	started  func() // runs before a start answers
	sendErr  error
	sent     []string // machine/session text clientMsgID
	starts   []assistantwire.StartParams
	spoke    []assistantwire.SessionRef
	reported []string
	logCh    chan string // optional signal for each Logf, for deterministic async waits
}

var _ Host = (*fakeHost)(nil)

// Logf records the line and signals logCh when one is set, so tests can wait for
// asynchronous work to finish without sleeping.
func (h *fakeHost) Logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	h.FakeBase.Logf(format, args...)
	if h.logCh != nil {
		select {
		case h.logCh <- line:
		default:
		}
	}
}

func newFake(t *testing.T) (*Component, *fakeHost, *tellStore) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), machine: "mac", open: map[string]bool{}}
	st := &tellStore{MemStore: &platformtest.MemStore{}}
	h.SetStore(st)
	h.SetDevices(assistantwire.Device{ID: "mac", Online: true})
	return New(h), h, st
}

func (h *fakeHost) MachineID(context.Context) string { return h.machine }

func (h *fakeHost) NoteReportTurn(session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reported = append(h.reported, session)
}

func (h *fakeHost) SendText(_ context.Context, ref assistantwire.SessionRef, text, clientMsgID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent = append(h.sent, ref.MachineID+"/"+ref.SessionID+" "+text+" "+clientMsgID)
	return h.sendErr
}

// StartUserSignedIn starts a conversation under an id of its own, which Health lists before the first words are typed.
func (h *fakeHost) StartUserSignedIn(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.starts = append(h.starts, p)
	id := fmt.Sprintf("started-%d", len(h.starts))
	if h.startErr != nil {
		if h.listed {
			h.open[p.MachineID+"/"+id] = true
		}
		return proto.Session{}, h.startErr
	}
	if h.started != nil {
		h.started()
	}
	return proto.Session{MachineID: p.MachineID, SessionID: id}, nil
}

func (h *fakeHost) TrainingChatOpen(_ context.Context, machine, session string, _ bool) bool {
	return h.open[machine+"/"+session]
}

func (h *fakeHost) UserSpoke(_ context.Context, ref assistantwire.SessionRef) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.spoke = append(h.spoke, ref)
}

// tellStore is the manager's store as the delivery sees it: the settings and the send receipts.
type tellStore struct {
	*platformtest.MemStore
	platformtest.SendReceipts
}

// receipt is what the store kept of key's send.
func (st *tellStore) receipt(t *testing.T, key string) (db.SendReceipt, bool) {
	t.Helper()
	r, found, err := st.ReadSendReceipt(t.Context(), receiptID(key))
	if err != nil {
		t.Fatal(err)
	}
	return r, found
}

func TestOngoingHealthRoutesTellAndWorkoutsAcrossDays(t *testing.T) {
	c, h, st := newFake(t)
	ctx := t.Context()
	setMode := func(on bool) {
		t.Helper()
		if err := st.PutSetting(ctx, settings.ProfileKey, map[string]bool{"health_main_chat": on}); err != nil {
			t.Fatal(err)
		}
	}
	setMode(true)
	create := func(id string, at time.Time) {
		t.Helper()
		if out, err := c.DeliverClaimed(ctx, id, "A workout note", "health-tell:"+id, at); err != nil || !out.accepted {
			t.Fatalf("delivery did not finish: %+v err=%v", out, err)
		}
	}
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	create("first-tell", midnight.Add(-time.Nanosecond))
	if len(h.starts) != 1 {
		t.Fatalf("starts = %v", h.starts)
	}
	sid := "started-1"
	h.open["mac/"+sid] = true
	create("second-tell", midnight)
	if len(h.starts) != 1 || len(h.sent) != 1 || !strings.HasPrefix(h.sent[0], "mac/"+sid+" ") {
		t.Fatalf("midnight split the conversation: starts=%v sends=%v", h.starts, h.sent)
	}
	for _, day := range []string{"", "2001-01-01", "2001-01-02"} {
		task, route, err := c.RouteWorkout(ctx, schedule.Task{Space: identity.SpaceHealth, WorkoutID: "report"}, day)
		route.Release()
		if err != nil || task.SessionID != sid || !route.UsesOngoingChat() {
			t.Fatalf("workout with training day %q targets %q: err=%v", day, task.SessionID, err)
		}
	}
	start := assistantwire.StartParams{Space: identity.SpaceHealth, Text: "another question"}
	c.KeepManualMainChat(ctx, start, proto.Session{MachineID: "mac", SessionID: "temporary"})
	if got := c.MainChat(ctx); got.SessionID != sid {
		t.Fatalf("temporary conversation replaced %s with %s", sid, got.SessionID)
	}
	delete(h.open, "mac/"+sid)
	create("third-tell", time.Now())
	if len(h.starts) != 2 {
		t.Fatalf("unavailable chat was not replaced: %v", h.starts)
	}
	replacement := "started-2"
	h.open["mac/"+replacement] = true
	setMode(false)
	task, routing, err := c.RouteWorkout(ctx, schedule.Task{Space: identity.SpaceHealth, WorkoutID: "report"}, "")
	if err != nil || task.SessionID != "" || routing.UsesOngoingChat() || c.MainChat(ctx).SessionID != "" {
		t.Fatalf("off mode still uses ongoing routing: %q err=%v", task.SessionID, err)
	}
	setMode(true)
	if got := c.MainChat(ctx); got.SessionID != replacement {
		t.Fatalf("turning back on chose %s, want %s", got.SessionID, replacement)
	}
}

func TestOngoingHealthWorkoutAndManualStartShareOnePointer(t *testing.T) {
	c, h, st := newFake(t)
	ctx := t.Context()
	if err := st.PutSetting(ctx, settings.ProfileKey, map[string]bool{"health_main_chat": true}); err != nil {
		t.Fatal(err)
	}
	task := schedule.Task{Space: identity.SpaceHealth, WorkoutID: "report", SessionID: "older", RunSessionID: "earlier-run"}
	first, route, err := c.RouteWorkout(ctx, task, "")
	if err != nil || !route.UsesOngoingChat() || first.SessionID != "" || first.RunSessionID != "" {
		t.Fatalf("first report should start a chat: %+v err=%v", first, err)
	}
	var done sync.WaitGroup
	done.Go(func() {
		c.KeepManualMainChat(ctx, assistantwire.StartParams{Space: identity.SpaceHealth, Text: "Another question"}, proto.Session{MachineID: "mac", SessionID: "manual"})
		second, route, err := c.RouteWorkout(ctx, task, "")
		defer route.Release()
		if err != nil || second.SessionID != "first" {
			t.Errorf("second report selected %q err=%v", second.SessionID, err)
		}
	})
	h.open["mac/first"] = true
	route.Keep(assistantwire.SessionRef{MachineID: "mac", SessionID: "first"}, false)
	route.Release()
	done.Wait()
}
