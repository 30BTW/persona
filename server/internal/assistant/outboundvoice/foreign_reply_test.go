package outboundvoice

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestForeignReplyApprovalFreezesPlainDelivery(t *testing.T) {
	const target, reply, text = "oc_example", "om_example", "Example response"
	choice := assistantwire.InboxOutboundOption{
		Connector: "peer", Key: "peer:owner", OptionKey: "owner", Identity: connectorwire.OutboundIdentityUser,
		ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedTarget: "6001",
	}
	for _, dispatch := range []string{target, "6001"} {
		choice.DispatchTarget = dispatch
		frozen := FreezeMessageSendOptionPayloads("larkcli", target, reply, false, "user", "",
			[]assistantwire.InboxOutboundOption{choice}, outboundtext.Message{EditableText: text, WireText: text})
		ref, thread, dest, body, _, _, _, _, hash, _, err := ResolvePreparedMessageSendDelivery(
			false, "larkcli", target, reply, false, "user", "", &choice, text, text, nil, false, frozen)
		if err != nil || ref != "" || thread || dest != dispatch || body != text || hash == "" {
			t.Fatalf("delivery target=%q ref=%q thread=%t err=%v", dest, ref, thread, err)
		}
		if _, _, _, _, _, _, _, _, _, _, err := ResolvePreparedMessageSendDelivery(
			false, "larkcli", target, reply, true, "user", "", &choice, text, text, nil, false, frozen); err == nil {
			t.Fatal("a thread must not become a plain post")
		}
	}
}
