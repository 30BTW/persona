package orcahost_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

func startBotsBridge(t *testing.T, resolve func(proto.Interaction) proto.Resolution, setup ...func(o *orcaisotest.Bots)) (*rpcBridge, *orcaisotest.Bots) {
	t.Helper()
	o := orcaisotest.NewBots(t)
	for _, fn := range setup {
		o.Set(fn)
	}
	h := startRPCBridge(t, &orcart.Client{MetaPath: o.Fake.MetaPath}, o.Fake.MetaPath+".chats",
		50*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond, resolve)
	waitUntil(t, "the Home Chat listed", func() bool { _, ok := h.row(orcaisotest.BotHomeUUID); return ok })
	return h, o
}

// A question of an item waiting on the owner is one card on the Home Chat with the bot's decisions and quick replies;
// it leaves the phone when the item no longer waits on that question.
func TestOrcaBotItemQuestionIsOneCardTakenDownWhenAnswered(t *testing.T) {
	h, o := startBotsBridge(t, nil)
	waitUntil(t, "the item's card", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.asked) > 0 })
	reads := o.Fake.Count("bots.items.list")
	waitUntil(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // still one card
	h.mu.Lock()
	asked := append([]proto.Interaction(nil), h.asked...)
	h.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("%d cards for one question", len(asked))
	}
	ix := asked[0]
	if ix.Kind != proto.IxQuestion || ix.SessionID != orcaisotest.BotHomeUUID || !strings.HasPrefix(ix.ID, "orcaitem_") || ix.Format != "markdown" ||
		len(ix.Questions) != 1 || !ix.Questions[0].MultiSelect || ix.Questions[0].Recommend != "" || len(ix.Questions[0].Options) != 2 ||
		ix.Questions[0].Options[0] != (proto.QuestionOption{Label: "Front end (Recommended)", Description: "items 1, 2 and 4"}) {
		t.Fatalf("card %+v", ix)
	}
	if q := ix.Questions[0].Question; !strings.HasPrefix(q, "**Find latency wins**\n\n**Conclusion:** room left.") ||
		!strings.HasSuffix(q, orcaisotest.BotQuestion) || strings.Contains(q, "- Not now") {
		t.Fatalf("question text %q", q)
	}
	o.Set(func(o *orcaisotest.Bots) { o.Status, o.Question = "working", "" }) // answered in Orca
	waitUntil(t, "the card withdrawn", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.cancels) == 1 && h.cancels[0] == ix.ID
	})
	if n := o.Fake.Count("bots.items.owner.comment"); n != 0 {
		t.Fatalf("answered %d times", n)
	}
}

// The owner's answer goes to the item in Orca's format, the bot's own labels in it, naming the question, with the card's
// id as the request id; it is posted once.
func TestOrcaBotItemAnswerGoesBackToOrca(t *testing.T) {
	h, o := startBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end (Recommended), Not now"}}
	})
	waitUntil(t, "the answer in Orca", func() bool { return o.Fake.Count("bots.items.owner.comment") > 0 })
	reads := o.Fake.Count("bots.items.list")
	waitUntil(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // still one answer
	got := o.Fake.Params("bots.items.owner.comment")
	if len(got) != 1 {
		t.Fatalf("answered %d times", len(got))
	}
	h.mu.Lock()
	id := h.asked[0].ID
	h.mu.Unlock()
	if got[0]["item"] != orcaisotest.BotItemUID || got[0]["questionId"] != "e4" || got[0]["text"] != "Front end, Not now" || got[0]["requestId"] != id {
		t.Fatalf("comment %v", got[0])
	}
}

// An answer Orca did not take is never dropped: while the item still waits on the question, it goes on the phone
// again as a card of its own, and the answer to that one lands, under that card's id.
func TestOrcaBotItemAnswerOrcaRefusedIsAskedAgain(t *testing.T) {
	h, o := startBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end"}}
	}, func(o *orcaisotest.Bots) { o.Refuse = 1 })
	waitUntil(t, "the answer to the second card in Orca", func() bool { return o.Fake.Count("bots.items.owner.comment") >= 2 })
	reads := o.Fake.Count("bots.items.list")
	waitUntil(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 }) // no third card
	h.mu.Lock()
	asked := append([]proto.Interaction(nil), h.asked...)
	h.mu.Unlock()
	got := o.Fake.Params("bots.items.owner.comment")
	if len(asked) != 2 || len(got) != 2 {
		t.Fatalf("%d cards and %d answers, want 2 and 2", len(asked), len(got))
	}
	if asked[0].ID != "orcaitem_b963875dc1c31250" || asked[1].ID != "orcaitem_77364c09a7fc775a" {
		t.Fatalf("card ids %q, %q", asked[0].ID, asked[1].ID)
	}
	if got[0]["requestId"] != asked[0].ID || got[1]["requestId"] != asked[1].ID || got[1]["text"] != "Front end" {
		t.Fatalf("answers %v", got)
	}
}

// Orca takes no owner's comment from the local socket: the answer goes into the chat that asked, once, and the question
// is not asked again (#41191; the other cases are in orcahost). It used to be dropped, which this test pinned (#19487).
func TestOrcaBotItemAnswerGoesIntoTheChatWhenOrcaTakesNoComment(t *testing.T) {
	h, o := startBotsBridge(t, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end"}}
	}, func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	waitUntil(t, "the answer in the chat", func() bool { return len(o.Took()) > 0 })
	reads := o.Fake.Count("bots.items.list")
	waitUntil(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 })
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := o.Took(); len(h.asked) != 1 || o.Fake.Count("bots.items.owner.comment") != 1 || len(got) != 1 || got[0].Chat != orcaisotest.BotHome {
		t.Fatalf("%d cards, %d comments and messages %+v, want one of each", len(h.asked), o.Fake.Count("bots.items.owner.comment"), got)
	}
}

// After a reset Orca closed the bot's first Home Chat, which the bridge now lists Closed: an item raised there is asked
// there (#50238), so whoever is sent to the chat that asks finds the question. That chat folds under the open Home Chat,
// whose chat shows the card too. The card names the bot, and is not the one an earlier Persona Link put on the Home Chat.
func TestOrcaBotItemRaisedInAClosedChatIsAskedThere(t *testing.T) {
	h, o := startBotsBridge(t, nil, func(o *orcaisotest.Bots) { o.Question = "" })
	o.Set(func(o *orcaisotest.Bots) { o.Home, o.Closed = orcaisotest.BotNewHome, true })
	waitUntil(t, "the first Home Chat listed closed", func() bool {
		s, ok := h.row(orcaisotest.BotHomeUUID)
		return ok && s.Status == proto.StatusOffline
	})
	o.Set(func(o *orcaisotest.Bots) { o.Question = "e4" }) // the item, raised in the first Home Chat, asks now
	waitUntil(t, "the item's card", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.asked) > 0 })
	h.mu.Lock()
	ix := h.asked[0]
	h.mu.Unlock()
	if ix.SessionID != orcaisotest.BotHomeUUID || ix.Bot == nil || *ix.Bot != (proto.BotRef{ID: orcaisotest.BotID, Name: "Helper"}) {
		t.Fatalf("asked on %q for %+v, want the chat it was raised in, %q", ix.SessionID, ix.Bot, orcaisotest.BotHomeUUID)
	}
	open, _ := startBotsBridge(t, nil)
	waitUntil(t, "the same item's card while the chat was open", func() bool { open.mu.Lock(); defer open.mu.Unlock(); return len(open.asked) > 0 })
	open.mu.Lock()
	defer open.mu.Unlock()
	was := open.asked[0]
	if was.ID == ix.ID || was.Bot == nil || !was.Bot.Home {
		t.Fatalf("the card on the Home Chat was %q for %+v, and is %q now", was.ID, was.Bot, ix.ID)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.cancels, []string{was.ID}) { // else the owner sees two, and the answer to that one goes nowhere
		t.Fatalf("withdrawn %v, want the card an earlier Persona Link left, %s", h.cancels, was.ID)
	}
}

// An item raised in a chat no list has is asked on the open Home Chat. Once that chat is listed, as when its owner opens
// it from the bot's chats, the question goes there: the first card is taken down, and there is one card again.
func TestOrcaBotItemQuestionFollowsTheChatThatAsks(t *testing.T) {
	withdrawn := make(chan struct{})
	h, o := startBotsBridge(t, func(ix proto.Interaction) proto.Resolution { // as the hub: a card withdrawn is dismissed
		if ix.SessionID == orcaisotest.BotHomeUUID {
			select {
			case <-withdrawn:
			case <-t.Context().Done():
			}
			return proto.Resolution{Dismiss: true}
		}
		<-t.Context().Done()
		return proto.Resolution{Dismiss: true}
	}, func(o *orcaisotest.Bots) {
		o.Raised = "orca_side_1"
		o.Chats = []orcaisotest.BotChat{{ID: "orca_side_1", Title: "Paint", Words: "Which blue?", Closed: true, At: 1795756200000}}
	})
	asked := func() []proto.Interaction {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.asked)
	}
	waitUntil(t, "the item's card", func() bool { return len(asked()) > 0 })
	first := asked()[0]
	if first.SessionID != orcaisotest.BotHomeUUID {
		t.Fatalf("asked on %q, want the open Home Chat", first.SessionID)
	}
	o.Set(func(o *orcaisotest.Bots) { o.Chats[0].Closed = false })
	waitUntil(t, "the card taken down", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return slices.Equal(h.cancels, []string{first.ID}) })
	close(withdrawn)
	waitUntil(t, "a card in the chat that asks", func() bool { return len(asked()) == 2 })
	if next := asked()[1]; next.SessionID != "orca_side_1" || next.ID == first.ID || next.Bot == nil || next.Bot.Home {
		t.Fatalf("asked again as %+v", next)
	}
	reads := o.Fake.Count("bots.items.list")
	waitUntil(t, "two more reads of the items", func() bool { return o.Fake.Count("bots.items.list") >= reads+2 })
	if got := asked(); len(got) != 2 {
		t.Fatalf("%d cards", len(got))
	}
}
