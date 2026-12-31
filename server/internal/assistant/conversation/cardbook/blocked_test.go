package cardbook

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

// A card that was told as a blocked bot's takes no answer, whoever gives it, and nothing is kept of the try: once it is told again
// without the block it takes one. A terminal's card can still be put away.
func TestACardOfABlockedBotTakesNoAnswer(t *testing.T) {
	bot := proto.BotRef{ID: "b1", Name: "Helper"}
	tell := func(b *Book, ix proto.Interaction, blocked bool) {
		_, name := fleetinventory.PlaceCard(ix, func(_, _ string) (proto.Session, bool) { return proto.Session{}, false },
			func(ix proto.Interaction) proto.Interaction { return ix }, func(string, string) (string, string, string, string) { return "", "", "", "" },
			func(string, string, string) (proto.BotRef, bool) { return bot, blocked }, func() string { return "Answer it in Orca." })
		b.NoteNamed(ix, name)
	}
	var b Book
	ask, screen := question("ask"), permission("screen")
	ask.Bot, screen.Bot = &bot, &bot
	screen.Kind, screen.TerminalOnly = proto.IxScreen, true
	reply := proto.Resolution{Answers: map[string]string{"which?": "a"}}
	byAssistant := reply
	byAssistant.AnsweredBy = proto.AnsweredByAssistant
	for _, ix := range []proto.Interaction{ask, screen} {
		put(&b, ix)
		tell(&b, ix, true)
	}
	if !b.InOrcaOnly("ask") || b.InOrcaOnly("gone") {
		t.Error("the book does not say how the card was told")
	}
	for _, r := range []proto.Resolution{reply, byAssistant, {Dismiss: true}} {
		if got := answer(&b, "ask", r); got.Outcome() != AnswerRefused || !errors.Is(got.Err(), cardanswer.ErrBotBlocked) {
			t.Errorf("%+v: %v %v", r, got.Outcome(), got.Err())
		}
	}
	if got := answer(&b, "screen", proto.Resolution{Dismiss: true}); got.Err() != nil {
		t.Errorf("a terminal's card put away: %v", got.Err())
	}
	tell(&b, ask, false)
	if got := answer(&b, "ask", reply); got.Err() != nil || got.Answer().Answers["which?"] != "a" {
		t.Errorf("the rule is lifted: %v %+v", got.Err(), got.Answer())
	}
}
