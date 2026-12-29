package schedule

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

type interruptedHost struct {
	Host
	row, raw     proto.Session
	missing, own bool
}

func (h *interruptedHost) Session(context.Context, string, string) (proto.Session, bool) {
	return h.row, true
}
func (h *interruptedHost) DecoratedSession(string, string) (proto.Session, bool) { return h.row, true }
func (h *interruptedHost) NodeSession(string, string) (proto.Session, bool)      { return h.raw, !h.missing }
func (h *interruptedHost) AgentState(s proto.Session, t time.Time) string {
	return fleetstate.AgentState(s, t)
}
func (h *interruptedHost) StateWithBackground(state string, s proto.Session) (string, bool) {
	return fleetstate.StateWithBackground(state, s)
}

func TestInterruptedScheduleIgnoresOnlyManagerCard(t *testing.T) {
	waiting := []proto.UndeliveredMessage{{Reason: proto.UndeliveredAwaitingReceipt, State: proto.UndeliveredWaiting}}
	for _, tt := range []struct {
		name     string
		change   func(*interruptedHost)
		wantBusy bool
	}{
		// #38583 / #47641: a restart-interrupted row explicitly attested with RestartGone
		// is settled, so a lone manager card does not keep scheduled tasks permanently busy.
		// A bare interrupted row without RestartGone remains conservatively busy.
		{"manager alone", nil, false},
		{"without restart_gone", func(h *interruptedHost) { h.raw.SetRestartGone(false); h.row.SetRestartGone(false) }, true},
		{"an own question", func(h *interruptedHost) { h.own = true }, true},
		{"changed count", func(h *interruptedHost) { h.row.PendingInteractions++ }, true},
		{"missing raw session", func(h *interruptedHost) { h.missing = true }, true},
		{"new turn", func(h *interruptedHost) { h.raw.Status = proto.StatusWorking }, true},
		{"native working", func(h *interruptedHost) { h.raw.State = proto.StateWorking }, true},
		{"native waiting", func(h *interruptedHost) { h.raw.State = proto.StateNeedsYou }, true},
		{"native unknown", func(h *interruptedHost) { h.raw.State = proto.StateUnknown }, true},
		{"native pending", func(h *interruptedHost) { h.raw.PendingInteractions = 1 }, true},
		{"native starting", func(h *interruptedHost) { h.raw.Starting = true }, true},
		{"starting", func(h *interruptedHost) { h.row.Starting = true }, true},
		{"queued delivery", func(h *interruptedHost) { h.row.Undelivered = &waiting }, true},
		{"workflow", func(h *interruptedHost) { h.raw.Workflows = []proto.Workflow{{Status: proto.WorkflowRunning}} }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := proto.Session{SessionID: "s", Status: proto.StatusInterrupted}
			raw.SetRestartGone(true)
			h := &interruptedHost{raw: raw, row: raw}
			h.row.State, h.row.PendingInteractions = proto.StateNeedsYou, 1
			if tt.change != nil {
				tt.change(h)
			}
			waits := fakeWaits{managerCards: 1, managerOnly: true, own: h.own}
			c := Component{host: h, cards: waits, questions: waits}
			if busy := c.SessionBusy(t.Context(), "m", "s"); busy != tt.wantBusy {
				t.Fatalf("busy=%v, want %v", busy, tt.wantBusy)
			}
			if !proto.BlocksPlannedSwitch(h.row) || h.row.PendingInteractions < 1 || h.row.State != proto.StateNeedsYou {
				t.Fatal("the private schedule check changed the published waiting card")
			}
		})
	}
}

func TestSessionBusyPreservesWaitingInputUnderNonblockingCards(t *testing.T) {
	msgs := []proto.UndeliveredMessage{{State: proto.UndeliveredFailed}, {State: proto.UndeliveredWaiting}}
	h := &interruptedHost{row: proto.Session{Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1, Undelivered: &msgs}}
	waits := fakeWaits{managerCards: 1, managerOnly: true}
	c := Component{host: h, cards: waits, questions: waits}
	if !c.SessionBusy(t.Context(), "m", "s") {
		t.Fatal("a scheduled turn could overtake the owner's waiting message without a logical reason")
	}
	msgs[1].State = proto.UndeliveredFailed
	if c.SessionBusy(t.Context(), "m", "s") {
		t.Fatal("messages already marked failed must not keep a scheduled turn waiting")
	}
}
