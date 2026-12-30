package lark

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPermissionCardRendersMessagePreviewAndTruncationNotice(t *testing.T) {
	botKey := proto.SenderKey("larkcli:bot")
	ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
		{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
	})
	ix.EditableText = strings.Repeat("x", maxEditInputRunes+50)
	ix.MessagePreview = &proto.ApprovalMessagePreview{
		Channel:        "message_send",
		Operation:      "send",
		TargetName:     "Ops room",
		TargetID:       "oc_ops",
		TargetKind:     proto.ApprovalMessageTargetGroup,
		SenderLabel:    "Persona Bot",
		SenderIdentity: "bot",
		Mentions:       []string{"Alice"},
		Attachments:    []string{"report.pdf"},
		Body:           "Full outgoing body visible even when editable text is long.",
		OriginalRunes:  len([]rune("Full outgoing body visible even when editable text is long.")),
	}
	view := assistantwire.AskView{Agent: "Persona", Tool: "Send message"}
	js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
	for _, want := range []string{"Ops room", "Persona Bot", "Alice", "report.pdf", ix.MessagePreview.Body} {
		if !strings.Contains(js, want) {
			t.Fatalf("preview card missing %q: %s", want, js)
		}
	}
	if findFormElementByName(root, "permission", "edited_text") != nil {
		t.Fatal("edited_text input must stay omitted over 1000 runes")
	}
	if !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.edit_text_too_long_in_card")) {
		t.Fatal("expected edit_text_too_long_in_card note")
	}

	longBody := strings.Repeat("A", maxMessagePreviewRunes+120)
	ix.MessagePreview = &proto.ApprovalMessagePreview{
		Channel:       "message_send",
		Operation:     "send",
		TargetName:    "Ops room",
		Body:          longBody,
		OriginalRunes: len([]rune(longBody)),
	}
	js, _ = parseCardMap(t, interactionCard(i18n.En, ix, view))
	if !strings.Contains(js, "card_cap") || !strings.Contains(js, "2620") {
		t.Fatalf("clipped preview must carry explicit card_cap notice with original_runes: %s", js)
	}

	ix.MessagePreview = &proto.ApprovalMessagePreview{
		Channel: "message_send", Operation: "send", TargetName: "Ops room",
		Body: strings.Repeat("B", 2000), Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 4000,
	}
	js, _ = parseCardMap(t, interactionCard(i18n.En, ix, view))
	if !strings.Contains(js, "preview_cap") || !strings.Contains(js, "4000") {
		t.Fatalf("truncated preview must carry its explicit notice: %s", js)
	}
}

func TestPermissionCardTruncatedPreviewWithoutOriginalRunesUsesGenericNotice(t *testing.T) {
	botKey := proto.SenderKey("larkcli:bot")
	ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
		{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
	})
	ix.MessagePreview = &proto.ApprovalMessagePreview{
		Channel:          "mcp_outward",
		Operation:        "write",
		TargetName:       "Ops room",
		Body:             "Partial body",
		Truncated:        true,
		TruncationReason: proto.MessagePreviewTruncationPreview,
	}
	js, _ := parseCardMap(t, interactionCard(i18n.En, ix, assistantwire.AskView{Agent: "Persona", Tool: "Send message"}))
	want := i18n.T(i18n.En, "assistant-feishu_cards.message_preview_truncated_unknown_length", i18n.Args{"reason": proto.MessagePreviewTruncationPreview})
	want = strings.TrimPrefix(want, "\n\n")
	if !strings.Contains(js, want) {
		t.Fatalf("incomplete preview without OriginalRunes must use generic notice: %s", js)
	}
	if strings.Contains(js, "full body is 0 runes") {
		t.Fatalf("unknown length must not be rendered as zero runes: %s", js)
	}

	ix.MessagePreview = &proto.ApprovalMessagePreview{
		Channel:          "mcp_outward",
		Operation:        "write",
		TargetName:       "Ops room",
		Body:             strings.Repeat("D", maxMessagePreviewRunes+120),
		Truncated:        true,
		TruncationReason: proto.MessagePreviewTruncationPreview,
	}
	js, _ = parseCardMap(t, interactionCard(i18n.En, ix, assistantwire.AskView{Agent: "Persona", Tool: "Send message"}))
	if !strings.Contains(js, "full length is unavailable") || strings.Contains(js, "2620") {
		t.Fatalf("upstream truncation without OriginalRunes must stay generic after card clipping: %s", js)
	}

	ix.MessagePreview = &proto.ApprovalMessagePreview{
		Channel:    "message_send",
		Operation:  "send",
		TargetName: "Ops room",
		Body:       strings.Repeat("A", maxMessagePreviewRunes+120),
	}
	js, _ = parseCardMap(t, interactionCard(i18n.En, ix, assistantwire.AskView{Agent: "Persona", Tool: "Send message"}))
	if !strings.Contains(js, "2620") || strings.Contains(js, "full length is unavailable") {
		t.Fatalf("card-side clipping must retain the length known from the retained body: %s", js)
	}
}

func TestNonInteractivePermissionCardRendersMessagePreview(t *testing.T) {
	ix := proto.Interaction{
		ID: "ix_plain_preview", Kind: proto.IxPermission, ToolName: "larkx_send",
		Summary: "Send to Release chat",
		MessagePreview: &proto.ApprovalMessagePreview{
			Channel: "larkx_send", Operation: "send", TargetName: "Release chat",
			Body: strings.Repeat("C", 2600), Truncated: true,
			TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 2600,
		},
	}
	js, _ := parseCardMap(t, interactionCard(i18n.En, ix, assistantwire.AskView{Agent: "Agent", Tool: "Send message"}))
	if !strings.Contains(js, "Release chat") || !strings.Contains(js, "card_cap") || !strings.Contains(js, "2600") {
		t.Fatalf("non-interactive preview card missing preview/notice: %s", js)
	}
}

func TestPermissionCardSummaryClipCarriesNotice(t *testing.T) {
	ix := proto.Interaction{
		ID: "ix_long_summary", Kind: proto.IxPermission, ToolName: "Bash",
		Summary: strings.Repeat("S", 2600),
	}
	js, _ := parseCardMap(t, interactionCard(i18n.En, ix, assistantwire.AskView{Agent: "Agent", Tool: "Bash"}))
	if !strings.Contains(js, "too long; see the rest in the app") {
		t.Fatalf("clipped summary must carry an explicit notice: %s", js)
	}
}
