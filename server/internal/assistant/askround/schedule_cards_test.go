package askround

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduleCardsRequireTheManagersLiveAsk(t *testing.T) {
	ix := proto.Interaction{ID: "ask", SessionID: "chat", MachineID: "box", Kind: proto.IxQuestion,
		ToolName: "ask_user", Resumable: true, NoHandBack: true, CreatedAt: time.Now()}
	current := func(other proto.Interaction) bool { return SameOccurrence(ix, other) }
	card := func(i proto.Interaction, claimed, native bool) fleetstate.ActiveCardView {
		return fleetstate.NewActiveCardView(i, i, i.CreatedAt, claimed, false, false, native, false, false, false, false, 0)
	}
	live := card(ix, false, false)
	if n, ok := ScheduleCards([]fleetstate.ActiveCardView{live}, "chat", current); !ok || n != 1 {
		t.Fatal("verified nonblocking card still occupies the turn")
	}
	stale, blocking, permission, foreign := ix, ix, ix, ix
	stale.CreatedAt = ix.CreatedAt.Add(-time.Minute)
	blocking.Resumable = false
	permission.Kind = proto.IxPermission
	foreign.NoHandBack = false
	for name, other := range map[string]fleetstate.ActiveCardView{
		"older occurrence":  card(stale, false, false),
		"synchronous":       card(blocking, false, false),
		"permission":        card(permission, false, false),
		"not manager owned": card(foreign, false, false),
		"native":            card(ix, false, true),
		"answering":         card(ix, true, false),
	} {
		if _, ok := ScheduleCards([]fleetstate.ActiveCardView{live, other}, "chat", current); ok {
			t.Errorf("ignored %s alongside the async ask", name)
		}
	}
}
