package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const refusedText = "API Error: Sample's safeguards flagged this session. Details: [some_category]"

type refusalFixture struct {
	s        *Service
	hub      *fakeHub
	posts    *[]map[string]any
	sess     proto.Session
	cat      assistantwire.ChatModelCatalog
	switches []assistantwire.ChatModelSwitchReq
	outcome  assistantwire.ChatSwitchOutcome
	message  botcard.Item
	readErr  error
}

func newRefusalFixture(t *testing.T) *refusalFixture {
	t.Helper()
	hub, posts := feishuHub("ou_a", time.Unix(100, 0))
	x := &refusalFixture{s: newTestService(t, hub), hub: hub, posts: posts, outcome: assistantwire.ChatSwitched}
	x.s.lang = string(i18n.En)
	x.sess = proto.Session{MachineID: "server", SessionID: "s1", Model: "vendor-b", TurnError: refusedText,
		ModelFallback: &proto.ModelRefusal{OriginalModel: "vendor-a[1m]", FallbackModel: "vendor-b"}}
	x.cat = assistantwire.ChatModelCatalog{Launcher: "claude", Current: proto.ExecutionSpec{Model: "alias-a"},
		Listed: proto.LauncherModels{Models: []proto.AgentModel{
			{ID: "alias-a", Name: "A", Resolved: "vendor-a"}, {ID: "vendor-b", Name: "B"},
			{ID: "vendor-c", Name: "C"}, {ID: "vendor-c[1m]", Name: "C long"}, {ID: "vendor-d", Name: "D"},
		}}}
	x.message.MessageID, x.message.ChatID, x.message.MsgType = "om_user", "oc_dm", "text"
	x.message.Body.Content, x.message.Sender.SenderType = `{"text":"the original question"}`, "user"
	x.s.ch().resolve = func(assistantwire.ChatTarget) (assistantwire.ChatResolved, error) {
		return assistantwire.ChatResolved{Machine: "server", Session: x.sess, Main: true}, nil
	}
	x.s.ch().catalog = func(q assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
		cat := x.cat
		for _, m := range cat.Listed.Models {
			cat.CandidateListed = cat.CandidateListed || m.ID == q.Candidate
		}
		return cat, nil
	}
	x.s.ch().switchModel = func(q assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error) {
		x.switches = append(x.switches, q)
		if x.outcome == assistantwire.ChatSwitched {
			x.cat.Current.Model = q.Patch.Model
		}
		return assistantwire.ChatModelSwitchResult{Outcome: x.outcome}, nil
	}
	hub.answerApp(AppFeishu, FeishuMessages, func(raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"message_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if x.readErr != nil || p.ID != x.message.MessageID {
			return map[string]any{}, x.readErr
		}
		return map[string]any{"items": []botcard.Item{x.message}}, nil
	})
	return x
}

func (x *refusalFixture) run() *channel.Run {
	return &channel.Run{ID: "fb_om_user", Channel: channel.Feishu, MachineID: "server", SessionID: "s1", ReplyTo: "om_user", Ext: map[string]string{}}
}

// card is the answer card a run ending with end posts.
func (x *refusalFixture) card(t *testing.T, r *channel.Run, end channel.End) string {
	t.Helper()
	*x.posts = nil
	var d assistantwire.FeishuAnswerDelivery
	if err := x.s.sink().answer(t.Context(), r, refusedText, "", time.Second, true, false, end, false, &d); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(*x.posts)
	return strings.ReplaceAll(string(b), `\`, "")
}

func (x *refusalFixture) press(t *testing.T, card, model, original string) *botcard.Toast {
	t.Helper()
	var a botcard.CardAction
	a.Context.ChatID, a.Context.MessageID = "oc_dm", card
	a.Action.Value = map[string]any{"a": "refusal", "m": "server", "s": "s1", "v": model}
	if original != "" {
		a.Action.Value["r"] = original
	}
	resp := x.s.chat().botCardAction(context.Background(), &a, "")
	if resp == nil || resp.Toast == nil {
		t.Fatalf("no toast: %+v", resp)
	}
	return resp.Toast
}

func (x *refusalFixture) say(key string) string {
	return i18n.T(i18n.En, "assistant-feishu_cards."+key)
}

func TestRefusedTurnOffersOtherModels(t *testing.T) {
	x := newRefusalFixture(t)
	got := x.card(t, x.run(), channel.EndError)
	for _, want := range []string{`"a":"refusal"`, `"v":"vendor-c"`, `"v":"vendor-d"`, `"r":"om_user"`, "Use C and resend"} {
		if !strings.Contains(got, want) {
			t.Errorf("card lacks %s: %s", want, got)
		}
	}
	// Whoever refused (under an alias, or with a context-window mark), and a second spelling of an offered model.
	for _, not := range []string{`"v":"alias-a"`, `"v":"vendor-b"`, `"v":"vendor-c[1m]"`} {
		if strings.Contains(got, not) {
			t.Errorf("card offers %s: %s", not, got)
		}
	}
}

func TestRefusedTurnAfterWorkOnlySwitches(t *testing.T) {
	x := newRefusalFixture(t)
	x.sess.TurnErrorAfterWork = true
	got := x.card(t, x.run(), channel.EndError)
	if !strings.Contains(got, `"v":"vendor-c"`) || strings.Contains(got, `"r":"om_user"`) {
		t.Fatalf("card after work: %s", got)
	}
	if toast := x.press(t, "om_card", "vendor-c", ""); toast.Type != "success" || len(x.switches) != 1 || len(x.s.ch().started) != 0 {
		t.Fatalf("toast %+v switches %v started %v", toast, x.switches, x.s.ch().started)
	}
}

// A card button's reply is no message of the owner's: its run answers the card, which must not be sent as their words.
func TestRefusedCardReplyOnlySwitches(t *testing.T) {
	x := newRefusalFixture(t)
	r := x.run()
	r.ID, r.ReplyTo = "fb_pvact-0123456789abcdef", "om_answer_card"
	if got := x.card(t, r, channel.EndError); !strings.Contains(got, `"v":"vendor-c"`) || strings.Contains(got, `"r":`) {
		t.Fatalf("card: %s", got)
	}
}

// What is sent again is what went in the first time: not the command before the words, which is not run again either.
func TestRefusalResendsTheWordsAfterACommand(t *testing.T) {
	for sent, want := range map[string]string{
		"/model vendor-a the original question":     "the original question",
		"/model vendor-a -- high tea at five":       "high tea at five",
		"/sample the original question":             "the original question",
		"/new the original question":                "the original question",
		"/new --task the original question":         "the original question",
		"//model vendor-a the original question":    "/model vendor-a the original question",
		"//new the original question":               "/new the original question",
		"/compact the original question":            "/compact the original question",
		"what does /model vendor-a the original do": "what does /model vendor-a the original do",
	} {
		t.Run(sent, func(t *testing.T) {
			x := newRefusalFixture(t)
			spec := proto.ExecutionSpec{Runtime: "claude", Model: "vendor-a"}
			x.cat.Choices = []proto.CombinationVerdict{{Spec: spec}}
			x.cat.Aliases = []assistantwire.ChatModelAlias{{Name: "sample", Spec: spec}}
			body, _ := json.Marshal(map[string]string{"text": sent})
			x.message.Body.Content = string(body)
			if toast := x.press(t, "om_card", "vendor-c", "om_user"); toast.Type != "success" {
				t.Fatalf("toast %+v", toast)
			}
			started := x.s.ch().started
			if len(started) != 1 || !strings.HasSuffix(strings.TrimSpace(started[0].text), want) || want[0] != '/' && strings.Contains(started[0].text, sent) && sent != want {
				t.Fatalf("resent %+v", started)
			}
			if len(x.switches) != 1 || x.switches[0].Patch.Model != "vendor-c" {
				t.Fatalf("the command ran again: %+v", x.switches)
			}
		})
	}
}

func TestRefusalChoicesNotOffered(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*refusalFixture, *channel.Run)
		end    channel.End
	}{
		"the fallback answered":    {func(x *refusalFixture, _ *channel.Run) { x.sess.TurnError = "" }, channel.EndDone},
		"another error":            {func(x *refusalFixture, _ *channel.Run) { x.sess.TurnError = "API Error: 503" }, channel.EndError},
		"working again":            {func(x *refusalFixture, _ *channel.Run) { x.sess.Status = proto.StatusWorking }, channel.EndError},
		"no other model":           {func(x *refusalFixture, _ *channel.Run) { x.cat.Listed.Models = x.cat.Listed.Models[:2] }, channel.EndError},
		"a group's topic":          {func(_ *refusalFixture, r *channel.Run) { r.Ext["chat"], r.Ext["thread"] = "oc_g", "omt_1" }, channel.EndError},
		"a coding agent's session": {func(_ *refusalFixture, r *channel.Run) { r.TargetKind = targetAgent }, channel.EndError},
	} {
		t.Run(name, func(t *testing.T) {
			x := newRefusalFixture(t)
			r := x.run()
			tc.change(x, r)
			if got := x.card(t, r, tc.end); strings.Contains(got, `"a":"refusal"`) {
				t.Fatalf("offered: %s", got)
			}
		})
	}
}

func TestRefusalPressSwitchesAndResendsOnce(t *testing.T) {
	x := newRefusalFixture(t)
	if toast := x.press(t, "om_card", "vendor-c", "om_user"); toast.Type != "success" || toast.Content != x.say("refusal_resent") {
		t.Fatalf("toast %+v", toast)
	}
	started := x.s.ch().started
	if len(x.switches) != 1 || x.switches[0].Patch.Model != "vendor-c" || x.switches[0].ListedLauncher != "claude" || len(started) != 1 {
		t.Fatalf("switches %+v started %+v", x.switches, started)
	}
	// A new delivery ID, as the refused message's is spent; the answer still goes to the owner's message.
	if g := started[0]; g.messageID != "om_card" || g.replyTo != "om_user" || !strings.Contains(g.text, "the original question") {
		t.Fatalf("resent %+v", g)
	}
	// Any later press of this card does nothing, also when the new model refused too.
	if toast := x.press(t, "om_card", "vendor-d", "om_user"); toast.Content != x.say("already_handled") {
		t.Fatalf("second press %+v", toast)
	}
	if len(x.switches) != 1 || len(x.s.ch().started) != 1 {
		t.Fatalf("second press acted: %+v %+v", x.switches, x.s.ch().started)
	}
	// That refusal's own card resends the owner's message, not the first card.
	if toast := x.press(t, "om_card_2", "vendor-d", "om_user"); toast.Type != "success" || len(x.s.ch().started) != 2 {
		t.Fatalf("second card %+v", toast)
	}
}

func TestRefusalPressRefusesSafely(t *testing.T) {
	for name, tc := range map[string]struct {
		change   func(*refusalFixture)
		want     string
		switched int
	}{
		"answered since":        {func(x *refusalFixture) { x.sess.TurnError = "" }, "card_expired", 0},
		"working since":         {func(x *refusalFixture) { x.sess.Status = proto.StatusWorking }, "card_expired", 0},
		"message recalled":      {func(x *refusalFixture) { x.message.Deleted = true }, "refusal_message_gone", 0},
		"a card, not a message": {func(x *refusalFixture) { x.message.Sender.SenderType = "app" }, "refusal_message_gone", 0},
		"a command alone":       {func(x *refusalFixture) { x.message.Body.Content = `{"text":"/model"}` }, "refusal_message_gone", 0},
		"message not read":      {func(x *refusalFixture) { x.readErr = errors.New("no permission") }, "refusal_message_gone", 0},
		"switch turned down":    {func(x *refusalFixture) { x.outcome = assistantwire.ChatRefused }, "model_refused", 1},
		"switch still queued":   {func(x *refusalFixture) { x.outcome = assistantwire.ChatQueued }, "model_queued", 1},
	} {
		t.Run(name, func(t *testing.T) {
			x := newRefusalFixture(t)
			tc.change(x)
			toast := x.press(t, "om_card", "vendor-c", "om_user")
			if toast.Content != x.say(tc.want) || len(x.switches) != tc.switched || len(x.s.ch().started) != 0 {
				t.Fatalf("toast %+v switches %d started %d", toast, len(x.switches), len(x.s.ch().started))
			}
		})
	}
	x := newRefusalFixture(t)
	if toast := x.press(t, "om_card", "vendor-gone", "om_user"); toast.Type != "error" || len(x.switches) != 0 || len(x.s.ch().started) != 0 {
		t.Fatalf("a model no longer listed: %+v", toast)
	}
}
