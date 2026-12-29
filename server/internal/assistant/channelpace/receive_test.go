package channelpace

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// gateBook answers only what Receive asks before it runs or answers anything; the rest of the interface is nil, so going
// past the gate panics.
type gateBook struct {
	ReceiveBook
	view channel.View
	err  error
}

func (gateBook) ThreadBindingCurrent(Binding) bool { return true }
func (gateBook) BotLang(context.Context) i18n.Lang { return i18n.En }
func (b gateBook) PluginView(context.Context, string) (channel.View, bool, error) {
	return b.view, b.view.ID != "", b.err
}

// A message the channel cannot vouch for reaches neither a card nor a command. One whose plugin is not listed waits.
func TestReceiveGate(t *testing.T) {
	no, yes := false, true
	im, mention := channel.View{ID: "c", Kind: channel.KindIM}, channel.View{ID: "c", Kind: channel.KindMention}
	visitor := &wire.ChannelGuestIdentity{}
	for name, tc := range map[string]struct {
		m     channel.Message
		book  gateBook
		retry bool
	}{
		"mention, owner not said": {channel.Message{}, gateBook{view: mention}, false},
		"mention, not the owner":  {channel.Message{Owner: &no}, gateBook{view: mention}, false},
		"im, not the owner":       {channel.Message{Owner: &no}, gateBook{view: im}, false},
		"im, a visitor":           {channel.Message{Guest: visitor}, gateBook{view: im}, false},
		"im, a visitor as owner":  {channel.Message{Owner: &yes, Guest: visitor}, gateBook{view: im}, false},
		"plugin not listed":       {channel.Message{}, gateBook{}, true},
		"list not read":           {channel.Message{}, gateBook{err: errors.New("offline")}, true},
	} {
		for _, text := range []string{"North", "/status"} {
			tc.m.ID, tc.m.Text = "m1", text
			_, handled, err := Receive(t.Context(), tc.book, nil, NewBinding("c", "", 0, 0, 0), tc.m, "action", ReceiveHooks{})
			var retry *Retry
			if err == nil || handled || errors.As(err, &retry) != tc.retry {
				t.Errorf("%s, %q: handled=%v err=%v, want retry=%v", name, text, handled, err, tc.retry)
			}
		}
	}
}

func TestReceiveMessageRefusesAVisitor(t *testing.T) {
	for _, owner := range []string{``, `"owner":true,`, `"owner":false,`} {
		_, err := ReceiveMessage(json.RawMessage(`{"id":"m1",` + owner + `"text":"North","guest":{"version":1,"sender_id":"u","chat_id":"c","trigger":"agent","request_id":"m1"}}`))
		if !errors.Is(err, ErrMessageNotOwner) {
			t.Errorf("%s: err = %v, want it refused as not the owner's", owner, err)
		}
	}
}

func TestReceiveMessageValidatesPurposeAndTargetOverride(t *testing.T) {
	good := `{"id":"m1","owner":true,"text":"hi","purpose":"lark.agent","model_override":{"model":" opus ","effort":" high "},"target_override":{"kind":"main"}}`
	m, err := ReceiveMessage(json.RawMessage(good))
	if err != nil {
		t.Fatalf("valid payload rejected: %v", err)
	}
	if m.Purpose != "lark.agent" || m.ModelOverride == nil || m.ModelOverride.Model != "opus" || m.ModelOverride.Effort != "high" || m.TargetOverride == nil || m.TargetOverride.Kind != channel.TargetMain {
		t.Fatalf("unexpected normalized message: %#v", m)
	}
	for _, raw := range []string{
		`{"id":"m2","owner":true,"text":"hi","purpose":"invalid.purpose"}`,
		`{"id":"m3","owner":true,"text":"hi","target_override":{"kind":"agent"}}`,
		`{"id":"m4","owner":true,"text":"hi","target_override":{"kind":"conversation"}}`,
	} {
		if _, err := ReceiveMessage(json.RawMessage(raw)); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}

func TestUnverifiedIMCannotIssueCommandsOrAnswerCards(t *testing.T) {
	book := gateBook{view: channel.View{ID: "c", Kind: channel.KindIM}}
	for _, text := range []string{" /stop", "approve"} {
		forwarded := false
		hooks := ReceiveHooks{forward: func(m channel.Message, _ channel.View) (*channel.Run, error) {
			forwarded = true
			if m.VerifiedOwner() {
				t.Fatal("missing attestation acquired owner authority")
			}
			return nil, nil
		}}
		m := channel.Message{ID: "m1", Text: text}
		_, handled, err := Receive(t.Context(), book, nil, NewBinding("c", "", 0, 0, 0), m, "action", hooks)
		if handled || forwarded != (text == "approve") || (err != nil) != (text == " /stop") {
			t.Errorf("%q: handled=%v forwarded=%v err=%v", text, handled, forwarded, err)
		}
	}
}
