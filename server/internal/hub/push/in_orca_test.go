package push

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// What was held back about a blocked bot's card is listed without its words, also where it was merged into another entry about the same
// chat, and with them again once the card is told as another's. The record itself keeps them.
func TestLeaveToOrca(t *testing.T) {
	entry := func(key, session string) HeldPush {
		return HeldPush{RelatedKey: key, MachineID: "mac", SessionID: session, Title: "SECRET", Body: "SECRET", Also: []string{"SECRET"}}
	}
	list := []HeldPush{entry("ix:ask", "chat"), entry("ix:earlier", "chat"), entry("ix:other", "chat2"), entry("todo:1", "chat")}
	card := proto.Interaction{ID: "ask", MachineID: "mac", SessionID: "chat", Bot: &proto.BotRef{ID: "b1", Blocked: true}}
	want := func(what string, bare ...bool) {
		t.Helper()
		for i, e := range list {
			if got := e.Listed(); (got.Title == "" && got.Body == "" && got.Also == nil) != bare[i] || got.RelatedKey != e.RelatedKey || e.Title == "" || len(e.Also) != 1 {
				t.Errorf("%s: %+v, kept as %+v", what, got, e)
			}
		}
	}
	if !LeaveToOrca(list, card) || LeaveToOrca(list, card) {
		t.Error("a change is not told once")
	}
	want("blocked", true, true, false, false)
	card.Bot = &proto.BotRef{ID: "b1"}
	if !LeaveToOrca(list, card) {
		t.Error("the lift changes nothing")
	}
	want("lifted", false, false, false, false)
	if LeaveToOrca(list, proto.Interaction{ID: "plain", MachineID: "mac", SessionID: "plain"}) {
		t.Error("a card of nobody's bot changes something")
	}
	if clone := CloneHeld(list); len(clone) != 4 || &clone[0].Also[0] == &list[0].Also[0] {
		t.Error("the copy shares what it is made of")
	}
}
