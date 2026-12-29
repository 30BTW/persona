package outboundvoice

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBuildMessageSendPreviewAndInteractionCarryCanonicalFields(t *testing.T) {
	opts := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Label: "Persona Bot",
		Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		ResolvedName: "Ops room",
	}}
	prepared := outboundtext.Message{
		EditableText: "Ship the release on Friday.",
		WireText:     "Ship the release on Friday.",
		Bindings:     []outboundtext.Binding{{UserID: "ou_alice", Token: "Alice", SupportsLarkAt: true}},
	}
	preview := BuildMessageSendPreview(
		i18n.En, "larkcli", "oc_ops", "Ops room", "om_1", "Alice: ship it", "bot",
		"larkcli:bot", opts, prepared, "",
	)
	if preview.Channel != "message_send" || preview.Operation != "send" {
		t.Fatalf("channel/operation = %q/%q", preview.Channel, preview.Operation)
	}
	if preview.TargetName != "Ops room" || preview.TargetID != "oc_ops" || preview.TargetKind != proto.ApprovalMessageTargetGroup {
		t.Fatalf("target = %+v", preview)
	}
	if preview.Body != prepared.EditableText || preview.OriginalRunes != len([]rune(prepared.EditableText)) || !preview.Editable {
		t.Fatalf("body metadata = %+v", preview)
	}
	if preview.BodySHA256 != proto.DraftSHA256(prepared.EditableText) {
		t.Fatalf("body sha = %q", preview.BodySHA256)
	}
	if preview.SenderKey != "larkcli:bot" || preview.SenderIdentity != "bot" || preview.SenderLabel == "" {
		t.Fatalf("sender = key %q identity %q label %q", preview.SenderKey, preview.SenderIdentity, preview.SenderLabel)
	}
	if len(preview.Mentions) != 1 || preview.Mentions[0] != "Alice" {
		t.Fatalf("mentions = %v", preview.Mentions)
	}
	if preview.ReplyTo != "om_1" || preview.ReplyPreview != "Alice: ship it" {
		t.Fatalf("reply = %q / %q", preview.ReplyTo, preview.ReplyPreview)
	}

	now := time.Now().UTC()
	ix := BuildMessageSendInteraction("ix_1", "m", "s", "summary", prepared.EditableText, preview.BodySHA256, false,
		[]proto.SenderOption{{Key: "larkcli:bot", Label: "Persona Bot", Identity: proto.OutboundIdentityBot}},
		"larkcli:bot", nil, nil, now, now.Add(time.Minute), preview)
	if ix.MessagePreview == nil || ix.MessagePreview.Body != prepared.EditableText || ix.MessagePreview.Channel != "message_send" || ix.MessagePreview.Operation != "send" {
		t.Fatalf("interaction preview = %+v", ix.MessagePreview)
	}
	if ix.MessagePreview.TargetName != "Ops room" || len(ix.MessagePreview.Mentions) != 1 || !ix.MessagePreview.Editable {
		t.Fatalf("interaction preview metadata = %+v", ix.MessagePreview)
	}
	if !ix.RequiresReview {
		t.Fatal("prepared outward message_send card must require full-card review")
	}

	emptyEdit := BuildMessageSendInteraction("ix_2", "m", "s", "summary", "", preview.BodySHA256, false, nil,
		"larkcli:bot", nil, nil, now, now.Add(time.Minute), preview)
	if !emptyEdit.RequiresReview {
		t.Fatal("prepared outward card without editable text must require review")
	}
	truncated := preview
	truncated.Truncated = true
	truncated.TruncationReason = proto.MessagePreviewTruncationPreview
	truncated.OriginalRunes = 9000
	truncIx := BuildMessageSendInteraction("ix_3", "m", "s", "summary", prepared.EditableText, preview.BodySHA256, false, nil,
		"larkcli:bot", nil, nil, now, now.Add(time.Minute), truncated)
	if !truncIx.RequiresReview {
		t.Fatal("truncated outward preview must require review")
	}
	if !strings.Contains(truncIx.MessagePreview.TruncationReason, "preview_cap") || truncIx.MessagePreview.OriginalRunes != 9000 {
		t.Fatalf("truncated preview metadata = %+v", truncIx.MessagePreview)
	}

	fallback := BuildMessageSendInteraction("ix_4", "m", "s", "summary", prepared.EditableText, "", false,
		[]proto.SenderOption{{Key: "larkcli:bot", Label: "Persona Bot", Identity: proto.OutboundIdentityBot}},
		"larkcli:bot", nil, nil, now, now.Add(time.Minute))
	if fallback.MessagePreview == nil || fallback.MessagePreview.Body != prepared.EditableText ||
		fallback.MessagePreview.Channel != "message_send" || fallback.MessagePreview.Operation != "send" ||
		!fallback.MessagePreview.Editable || fallback.MessagePreview.BodySHA256 != proto.DraftSHA256(prepared.EditableText) ||
		fallback.MessagePreview.OriginalRunes != len([]rune(prepared.EditableText)) ||
		fallback.MessagePreview.SenderLabel != "Persona Bot" || fallback.MessagePreview.SenderIdentity != "bot" {
		t.Fatalf("fallback preview = %+v", fallback.MessagePreview)
	}
}
