package cardbook_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq/codexqtest"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type keptIntents struct{ cardbook.NativeStore }

func (keptIntents) SaveIntent(context.Context, proto.Interaction, *db.CodexQuestionIntent) error {
	return nil
}

type planSessions struct{ list *fleetinventory.SessionList }

func (p planSessions) PlanState(machine, session string) (bool, string) {
	return p.list.PlanState(machine, machine, session)
}

func TestQueuedCodexAnswerRechecksFirstReconnectStop(t *testing.T) {
	var cards cardbook.Book
	var list fleetinventory.SessionList
	ix := codexqtest.QueuedQuestion("cxq_reconnect")
	ix.MachineID, ix.ToolUseID, ix.NativeQuestionIndices = "mac", "call", []int{0}
	p := cardbooktest.PendNode(&cards, ix, nil)
	queued := cards.Answer(t.Context(), ix.ID, proto.Resolution{Answers: map[string]string{"Color?": "Green"}},
		cardbook.NewAnswerer("", func(proto.Interaction) bool { return true }), planSessions{&list}, keptIntents{})
	if queued.Outcome() != cardbook.AnswerQueued || !queued.Deliver() {
		t.Fatalf("the answer was not queued: outcome %d, %v", queued.Outcome(), queued.Err())
	}
	_, recheck, _ := cards.QueueOf(p).Signals()
	working := []proto.Session{{SessionID: ix.SessionID, Agent: ix.Agent, Status: proto.StatusWorking}}
	list.KeepObserved(fleetinventory.Observe(ix.MachineID, working, time.Time{}, nil, fleetinventory.Previous{}, false))
	before := list.Previous(ix.MachineID)
	stopped := []proto.Session{{SessionID: ix.SessionID, Agent: ix.Agent, Status: proto.StatusDone}}
	o := fleetinventory.Observe(ix.MachineID, stopped, time.Now(), stopped, before, true)
	cards.RecheckIdle(o, &list)
	kept, ok := list.Previous(ix.MachineID).Lookup(ix.SessionID)
	status, _, _, _ := kept.LastObservation()
	if !ok || status != proto.StatusUnknown || len(recheck) != 1 {
		t.Fatalf("reconnect: kept %q, rechecks %d; want unknown and one recheck", status, len(recheck))
	}
}
