package supervisequeue

import (
	"fmt"
	"strings"

	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestQueuedDecisionNeedsMain(t *testing.T) {
	now := time.Now()
	asked := now.Add(-time.Minute)
	for _, tc := range []struct {
		name string
		live Decision
		want bool
	}{
		{"pending", NewDecision(asked, true, "", false), true},
		{"answered", NewDecision(asked, false, "", false), false},
		{"withdrawn", Decision{}, false},
		{"replaced", NewDecision(now.Add(-time.Second), true, "", false), false},
		{"card posted", NewDecision(asked, true, "card", false), false},
		{"held for briefing", NewDecision(asked, true, "", true), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.live.NeedsMain(asked, now, false); got != tc.want {
				t.Fatalf("NeedsMain = %v, want %v", got, tc.want)
			}
		})
	}
	live := NewDecision(asked, true, "", false)
	if !live.NeedsMain(time.Time{}, now, false) || live.NeedsMain(time.Time{}, asked.Add(-time.Second), false) {
		t.Fatal("legacy escalation did not respect the queue timestamp")
	}
	live = NewDecision(asked, true, "", true)
	if !live.NeedsMain(asked, now, true) {
		t.Fatal("a pending held fallback lost its wake")
	}
}

func TestHeldAsksAtDelivery(t *testing.T) {
	now := time.Now()
	var list HeldAsks
	card := proto.Interaction{ID: "pending", CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	list.Add(card, 1, true, true, now)
	card.ID = "answered"
	list.Add(card, 0, false, false, now)
	card.ID = "expired"
	list.Add(card, 0, false, true, card.ExpiresAt)
	card.ID, card.CreatedAt = "older", now.Add(-time.Minute)
	list.Add(card, 0, false, true, now)
	got := list.Render(func(id string) string { return id }, func(ix proto.Interaction) string { return ix.ID })
	if len(got) != 2 || got[0].ID != "older" || got[1].ID != "pending" || !got[1].Raised || !got[1].Reminded {
		t.Fatalf("live asks in delivery order: %+v", got)
	}
}

// A card claimed for an answer may still appear in the snapshot until delivery finishes.
func TestWaitingCardsOnlyListsOpenTaskCards(t *testing.T) {
	now := time.Unix(100, 0)
	rapid.Check(t, func(t *rapid.T) {
		var views []fleetstate.ActiveCardView
		var want []string
		for i, state := range rapid.SliceOfN(rapid.SampledFrom([]string{"waiting", "answered", "expired", "unlinked", "withdrawn"}), 1, 20).Draw(t, "states") {
			ix := proto.Interaction{ID: fmt.Sprintf("card-%02d", i), MachineID: "box", SessionID: "worker", ExpiresAt: now.Add(time.Hour)}
			switch state {
			case "waiting":
				want = append(want, "interaction_id="+ix.ID+" Choose a branch?")
			case "expired":
				ix.ExpiresAt = now
			case "unlinked":
				ix.MachineID = "other"
			case "withdrawn":
				continue
			}
			v := fleetstate.NewActiveCardView(ix, ix, now, state == "answered", false, false, false, false, false, false, false, 0)
			views = append(views, v)
		}
		linked := func(machine, session string) bool { return machine == "box" && session == "worker" }
		got := WaitingCards(views, now, linked, func(proto.Interaction) string { return "Choose\na branch?" })
		if got != strings.Join(want, "\n") {
			t.Fatalf("waiting cards %q, want %q", got, want)
		}
	})
}
