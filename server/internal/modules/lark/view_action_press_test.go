package lark

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// TestPVactCardActionRoutesReplyThroughViewAction exercises the pvact callback end to end through the lark dispatch:
// the button envelope is decoded and its reply is delivered as the owner's message to the conversation the card was
// bound to, via the same owner-message run path a normal inbound Feishu message uses.
func TestPVactCardActionRoutesReplyThroughViewAction(t *testing.T) {
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	s := newTestService(t, f)
	s.lang = string(i18n.En)

	const mid = "om_pvact_card"
	// The answer card was bound to an agent conversation when it was posted (rememberRun).
	s.chat().rememberBotThread(mid, botTarget{Kind: targetAgent, MachineID: "m1", SessionID: "s1"}, "scenario card")

	val, err := botcard.EncodeViewAction("fv-test", "scenario-3m", "用 300 万情景详细讲解")
	if err != nil {
		t.Fatal(err)
	}
	var a botcard.CardAction
	a.Context.MessageID = mid
	a.Context.ChatID = "oc_chat"
	a.Action.Value = val

	resp := s.chat().botCardAction(context.Background(), &a, "")
	if resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
		t.Fatalf("response = %+v, want success toast", resp)
	}
	if err := s.layer.Wait(context.Background()); err != nil {
		t.Fatalf("layer wait: %v", err)
	}

	runs := s.ch().started
	if len(runs) != 1 {
		t.Fatalf("StartRun calls = %d, want 1: %+v", len(runs), runs)
	}
	r := runs[0]
	if r.text != "用 300 万情景详细讲解" {
		t.Fatalf("delivered text = %q", r.text)
	}
	if r.t.Kind != assistantwire.ChatAgent || r.t.MachineID != "m1" || r.t.SessionID != "s1" {
		t.Fatalf("routed target = %+v, want m1/s1 agent", r.t)
	}
	if r.replyTo != mid {
		t.Fatalf("replyTo = %q, want real card %q", r.replyTo, mid)
	}
	if !strings.HasPrefix(r.messageID, botcard.PVactKind+"-") {
		t.Fatalf("client identity = %q, want stable pvact id", r.messageID)
	}
}

// TestPVactCardActionRejectsBadEnvelope ensures a tampered/unknown pvact value gets the expired-card toast and starts
// no run.
func TestPVactCardActionRejectsBadEnvelope(t *testing.T) {
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	s := newTestService(t, f)
	s.lang = string(i18n.En)

	var a botcard.CardAction
	a.Context.MessageID = "om_pvact_bad"
	a.Action.Value = map[string]any{"a": "pvact", "id": "x"} // reference-only, no reply
	resp := s.chat().botCardAction(context.Background(), &a, "")
	if resp == nil || resp.Toast == nil || resp.Toast.Type != "info" {
		t.Fatalf("response = %+v, want info toast", resp)
	}
	if len(s.ch().started) != 0 {
		t.Fatalf("bad envelope started runs: %+v", s.ch().started)
	}
}

// TestPVactInFlightKeyMatchesCardAndButton pins the dedup key shape used by runCardToastAction.
func TestPVactInFlightKeyMatchesCardAndButton(t *testing.T) {
	var a botcard.CardAction
	a.Context.MessageID = "om_1"
	a.Action.Value = map[string]any{"a": "pvact", "id": "btn"}
	if got := botcard.PVactInFlightKey(&a); got != "pvact:om_1:btn" {
		t.Fatalf("key = %q", got)
	}
}
