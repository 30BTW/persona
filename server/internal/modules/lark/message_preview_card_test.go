package lark

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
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
	if strings.Contains(js, `"allow":"1"`) || !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")) {
		t.Fatalf("clipped preview card must block Allow and ask for full review: %s", js)
	}

	ix.MessagePreview = &proto.ApprovalMessagePreview{
		Channel: "message_send", Operation: "send", TargetName: "Ops room",
		Body: strings.Repeat("B", 2000), Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 4000,
	}
	js, _ = parseCardMap(t, interactionCard(i18n.En, ix, view))
	if !strings.Contains(js, "preview_cap") || !strings.Contains(js, "4000") {
		t.Fatalf("truncated preview must carry its explicit notice: %s", js)
	}
	if strings.Contains(js, `"allow":"1"`) || !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")) {
		t.Fatalf("truncated preview card must block Allow and ask for full review: %s", js)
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
	if strings.Contains(js, `"allow":"1"`) || !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")) {
		t.Fatalf("non-interactive truncated preview card must block Allow: %s", js)
	}
}

func TestPermissionPreviewReviewGateCases(t *testing.T) {
	cases := map[string]struct {
		ix   proto.Interaction
		want bool
	}{
		"full preview":                 {proto.Interaction{Kind: proto.IxPermission, ToolName: "larkx_send", MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Body: "hi"}}, false},
		"editable only":                {proto.Interaction{Kind: proto.IxPermission, ToolName: "message_send", EditableText: "draft"}, false},
		"truncated":                    {proto.Interaction{Kind: proto.IxPermission, ToolName: "larkx_send", EditableText: "draft", MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Body: "hi", Truncated: true}}, true},
		"absent":                       {proto.Interaction{Kind: proto.IxPermission, ToolName: "larkx_send"}, true},
		"blank body":                   {proto.Interaction{Kind: proto.IxPermission, ToolName: "larkx_send", MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Body: "  "}}, true},
		"requires review":              {proto.Interaction{Kind: proto.IxPermission, ToolName: "larkx_send", RequiresReview: true, MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Body: "hi"}}, true},
		"card clipped":                 {proto.Interaction{Kind: proto.IxPermission, ToolName: "larkx_send", MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Body: strings.Repeat("x", maxMessagePreviewRunes+1)}}, true},
		"requires review non outward":  {proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", RequiresReview: true}, true},
		"exact owner proposal":         {proto.Interaction{Kind: proto.IxPermission, ToolName: "owner_action_item", OutwardWrite: true, OwnerProposal: true, ApprovalBatchID: "batch_1"}, false},
		"owner proposal without batch": {proto.Interaction{Kind: proto.IxPermission, ToolName: "owner_action_item", OutwardWrite: true, OwnerProposal: true}, true},
		"non outward permission":       {proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := permissionNeedsFullReview(tc.ix); got != tc.want {
				t.Fatalf("permissionNeedsFullReview = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPermissionPreviewCallbackRejectsBlockedAllow(t *testing.T) {
	cases := map[string]struct {
		ix   proto.Interaction
		want string
	}{
		"truncated preview": {
			ix: proto.Interaction{
				ID: "ix_blocked_trunc", Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
				MessagePreview: &proto.ApprovalMessagePreview{Channel: "message_send", Operation: "send", Body: "hi", Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview},
			},
			want: i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app"),
		},
		"non-truncation review floor": {
			ix: proto.Interaction{
				ID: "ix_blocked_review", Kind: proto.IxPermission, ToolName: "larkx_send", RequiresReview: true,
				MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "hi"},
			},
			want: i18n.T(i18n.En, "assistant-feishu_cards.permission_review_in_app"),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, c := setupCardActionTest(t, i18n.En, tc.ix)
			ev := makeCardActionEvent(t, map[string]any{"a": "ix", "id": tc.ix.ID, "allow": "1"}, map[string]any{})
			resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_blocked"})
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "warning" || resp.Toast.Content != tc.want || len(s.ch().resolved) != 0 {
				t.Fatalf("blocked allow callback = %+v err=%v resolved=%d, want warning %q and no resolution", resp, err, len(s.ch().resolved), tc.want)
			}
		})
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

func TestPermissionCardFieldsSuppressInlineAllowWhenFullReviewRequired(t *testing.T) {
	ix := proto.Interaction{
		ID: "ix_fields_review", Kind: proto.IxPermission, ToolName: "larkx_send", RequiresReview: true,
		Fields:         []proto.Field{{Key: "project", Label: "Project"}},
		MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "hi"},
	}
	view := assistantwire.AskView{Agent: "Persona", Tool: "Send message", OpenLabel: "Open Persona", OpenURL: "https://example.com/session"}
	js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
	if findFormElementByName(root, "permission", "permission_allow") != nil || strings.Contains(js, `"allow":"1"`) {
		t.Fatalf("fields card under full review must suppress the inline Allow form: %s", js)
	}
	for _, key := range []string{"assistant-feishu_cards.permission_review_in_app", "assistant-feishu_cards.fields_in_app"} {
		if !strings.Contains(js, i18n.T(i18n.En, key)) {
			t.Fatalf("fields card missing %s: %s", key, js)
		}
	}
	if !strings.Contains(js, `"allow":"0"`) || !strings.Contains(js, `"type":"primary"`) {
		t.Fatalf("fields card must route to Open-in-App and Deny: %s", js)
	}
}

func TestPermissionReviewNoteUsesReasonSpecificCopy(t *testing.T) {
	view := assistantwire.AskView{Agent: "Agent", Tool: "Send message"}
	full := proto.Interaction{
		ID: "ix_review_full", Kind: proto.IxPermission, ToolName: "larkx_send", RequiresReview: true,
		MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Body: "hi"},
	}
	js, _ := parseCardMap(t, interactionCard(i18n.En, full, view))
	if strings.Contains(js, `"allow":"1"`) || !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.permission_review_in_app")) ||
		strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")) {
		t.Fatalf("non-truncation review floor must use reason-specific copy without Allow: %s", js)
	}
	truncated := proto.Interaction{
		ID: "ix_review_trunc", Kind: proto.IxPermission, ToolName: "larkx_send",
		MessagePreview: &proto.ApprovalMessagePreview{Channel: "larkx_send", Body: "hi", Truncated: true},
	}
	js, _ = parseCardMap(t, interactionCard(i18n.En, truncated, view))
	if !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")) ||
		strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.permission_review_in_app")) {
		t.Fatalf("truncated preview must keep the truncation copy: %s", js)
	}
}

// TestPermissionReviewGateProperty checks that rendering and the allow callback agree for RequiresReview,
// truncated/overlong previews, Fields, and exact OwnerProposal cards.
func TestPermissionReviewGateProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		requires := rapid.Bool().Draw(rt, "requires_review")
		previewKind := rapid.SampledFrom([]string{"none", "blank", "truncated", "too_long", "full"}).Draw(rt, "preview")
		withFields := rapid.Bool().Draw(rt, "fields")
		exactProposal := rapid.Bool().Draw(rt, "exact_proposal")
		ix := proto.Interaction{
			ID: "ix_prop_gate", MachineID: "server", SessionID: "s1", Kind: proto.IxPermission,
			ToolName: "larkx_send", OutwardWrite: true, RequiresReview: requires,
			Summary: "Send a message", CreatedAt: time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
		}
		if exactProposal {
			ix.OwnerProposal = true
			ix.ApprovalBatchID = "batch_prop"
			ix.Summary = strings.Repeat("p", 3000)
		}
		if withFields {
			ix.Fields = []proto.Field{{Key: "project", Label: "Project"}}
		}
		switch previewKind {
		case "blank":
			ix.MessagePreview = &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "  "}
		case "truncated":
			ix.MessagePreview = &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "hi", Truncated: true}
		case "too_long":
			ix.MessagePreview = &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: strings.Repeat("x", maxMessagePreviewRunes+1)}
		case "full":
			ix.MessagePreview = &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "hello"}
		}
		blocked := permissionNeedsFullReview(ix)
		if want := ix.RequiresReview || !outwardBodyFullyVisible(ix); blocked != want {
			rt.Fatalf("blocked=%v want=%v ix=%+v", blocked, want, ix)
		}
		js, root := parseCardMap(t, interactionCard(i18n.En, ix, outwardGateView()))
		hasAllow := hasAllowCallback(root) || strings.Contains(js, `"allow":"1"`)
		if blocked {
			if hasAllow || findFormElementByName(root, "permission", "permission_allow") != nil {
				rt.Fatalf("blocked card offered allow: %s", js)
			}
			wantNote := permissionReviewNote(i18n.En, ix)
			if !strings.Contains(js, wantNote) {
				rt.Fatalf("blocked card missing note %q: %s", wantNote, js)
			}
			s, c := setupCardActionTest(t, i18n.En, ix)
			ev := makeCardActionEvent(t, map[string]any{"a": "ix", "id": ix.ID, "allow": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano)}, map[string]any{})
			resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "prop_blocked"})
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Content != wantNote || len(s.ch().resolved) != 0 {
				rt.Fatalf("blocked callback = %+v err=%v resolved=%d want %q", resp, err, len(s.ch().resolved), wantNote)
			}
			return
		}
		if !hasAllow {
			rt.Fatalf("approvable card lacks allow: %s", js)
		}
		s, c := setupCardActionTest(t, i18n.En, ix)
		form := map[string]any{}
		if withFields {
			form["field0"] = "Example"
		}
		ev := makeCardActionEvent(t, map[string]any{"a": "ix", "id": ix.ID, "allow": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano)}, form)
		resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "prop_allow"})
		if err != nil || resp == nil || len(s.ch().resolved) != 1 || s.ch().resolved[0].r.Allow == nil || !*s.ch().resolved[0].r.Allow {
			rt.Fatalf("approvable callback = %+v err=%v resolved=%+v", resp, err, s.ch().resolved)
		}
	})
}
