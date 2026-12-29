package botcard

import "testing"

func TestMessageOwnerProofIsBoundToOneMessage(t *testing.T) {
	var ev MessageEvent
	ev.Message.MessageID = "om_topic"
	ev.Sender.SenderType, ev.Sender.SenderID.OpenID = "user", "ou_owner"
	ctx := WithMessageOwner(t.Context(), ev, "ou_owner")
	if !IsOwnerMessage(ctx, ev.Message.MessageID) || IsOwnerMessage(ctx, "om_other") || VerifiedOwnerProofFromContext(ctx) {
		t.Fatal("owner proof must apply only to the original message")
	}
	if IsOwnerMessage(WithVerifiedOwnerProof(t.Context()), ev.Message.MessageID) {
		t.Fatal("a card action cannot authenticate a message")
	}
	for _, owner := range []string{"", " ", "ou_other"} {
		if IsOwnerMessage(WithMessageOwner(ctx, ev, owner), ev.Message.MessageID) {
			t.Fatal("an unpaired or mismatched event inherited proof")
		}
	}
	ev.Message.MessageID = ""
	if IsOwnerMessage(WithMessageOwner(ctx, ev, "ou_owner"), "") {
		t.Fatal("a missing message ID must fail closed")
	}
}
