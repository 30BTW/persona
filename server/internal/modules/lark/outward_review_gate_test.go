package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// outwardGateView is a complete AskView with an open-app link so every rendered
// card keeps the open entry the gate must preserve.
func outwardGateView() assistantwire.AskView {
	return assistantwire.AskView{
		Agent:     "Persona",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://app.example.test/s/server/s_main",
	}
}

// outwardGateInteraction builds an outward permission card in the given shape.
func outwardGateInteraction(tool string, preview *proto.ApprovalMessagePreview, editable string, senders bool) proto.Interaction {
	ix := proto.Interaction{
		ID:             "ix_outward_gate",
		MachineID:      "server",
		SessionID:      "s_main",
		Kind:           proto.IxPermission,
		ToolName:       tool,
		Summary:        "Send a message to the team",
		CreatedAt:      time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
		MessagePreview: preview,
		EditableText:   editable,
	}
	if senders {
		key := proto.SenderKey("chat:bot")
		ix.SenderOptions = []proto.SenderOption{{Key: key, Label: "Team Bot", Identity: proto.OutboundIdentityBot}}
		ix.DefaultSender = key
	}
	return ix
}

// hasAllowCallback reports whether any button in the card carries an allow=1 callback value.
func hasAllowCallback(root map[string]any) bool {
	for _, btn := range findCardElementsByTag(root, "button") {
		if v := buttonCallbackValue(btn); v != nil && v["allow"] == "1" {
			return true
		}
	}
	return false
}

// TestOutwardPermissionReviewGateRendering covers the render regression table:
// a Feishu card that cannot show the complete outgoing body must not offer any
// Allow control, in either the plain or the interactive (sender/edit/form) branch.
func TestOutwardPermissionReviewGateRendering(t *testing.T) {
	body2500 := strings.Repeat("a", maxMessagePreviewRunes)
	body2501 := strings.Repeat("b", maxMessagePreviewRunes+1)
	body1001 := strings.Repeat("c", maxEditInputRunes+1)
	shortEditable := strings.Repeat("e", 100)

	preview := func(body string, truncated bool, reason string, original int) *proto.ApprovalMessagePreview {
		return &proto.ApprovalMessagePreview{
			Channel:          "message_send",
			Operation:        "send",
			TargetName:       "Ops room",
			Body:             body,
			Truncated:        truncated,
			TruncationReason: reason,
			OriginalRunes:    original,
		}
	}

	cases := []struct {
		name          string
		ix            proto.Interaction
		wantAllow     bool
		wantBody      string // prefix that must remain visible even when the full body is cut
		wantNotice    string // localized truncation marker that must remain visible
		exactProposal bool
	}{
		{
			name:      "complete 2500 rune preview plain branch keeps allow",
			ix:        outwardGateInteraction("message_send", preview(body2500, false, "", len([]rune(body2500))), "", false),
			wantAllow: true,
			wantBody:  strings.Repeat("a", 20),
		},
		{
			name:       "2501 rune body is locally cut and hides allow plain branch",
			ix:         outwardGateInteraction("message_send", preview(body2501, false, "", len([]rune(body2501))), "", false),
			wantAllow:  false,
			wantBody:   strings.Repeat("b", 20),
			wantNotice: "card_cap",
		},
		{
			name:       "upstream truncated preview hides allow plain branch",
			ix:         outwardGateInteraction("larkx_send", preview(strings.Repeat("d", 2000), true, proto.MessagePreviewTruncationPreview, 8001), "", false),
			wantAllow:  false,
			wantBody:   strings.Repeat("d", 20),
			wantNotice: "preview_cap",
		},
		{
			name:      "missing preview and no editable text hides allow",
			ix:        outwardGateInteraction("larkx_send", nil, "", false),
			wantAllow: false,
			wantBody:  "Send a message to the team",
		},
		{
			name:      "complete 2500 rune preview interactive branch keeps allow",
			ix:        outwardGateInteraction("message_send", preview(body2500, false, "", len([]rune(body2500))), "", true),
			wantAllow: true},
		{
			name:       "2501 rune body interactive branch hides form allow",
			ix:         outwardGateInteraction("message_send", preview(body2501, false, "", len([]rune(body2501))), shortEditable, true),
			wantAllow:  false,
			wantBody:   strings.Repeat("b", 20),
			wantNotice: "card_cap"},
		{
			name:       "upstream truncated preview with editable text hides allow",
			ix:         outwardGateInteraction("larkx_send", preview(strings.Repeat("d", 2000), true, proto.MessagePreviewTruncationPreview, 8001), shortEditable, false),
			wantAllow:  false,
			wantBody:   strings.Repeat("d", 20),
			wantNotice: "preview_cap"},
		{
			name:      "only editable full text within 1000 runes keeps allow",
			ix:        outwardGateInteraction("message_send", nil, strings.Repeat("e", maxEditInputRunes), false),
			wantAllow: true},
		{
			name:      "only editable text over 1000 runes hides allow",
			ix:        outwardGateInteraction("message_send", nil, body1001, false),
			wantAllow: false},
		{
			name:      "long editable text with complete 1001 rune preview keeps allow",
			ix:        outwardGateInteraction("message_send", preview(body1001, false, "", len([]rune(body1001))), body1001, false),
			wantAllow: true,
			wantBody:  strings.Repeat("c", 20)},
		{
			name:      "sender options do not bypass a cut preview",
			ix:        outwardGateInteraction("message_send", preview(body2501, false, "", len([]rune(body2501))), "", true),
			wantAllow: false},
		{
			name: "voice lint hard blocks do not bypass a cut preview",
			ix: func() proto.Interaction {
				ix := outwardGateInteraction("message_send", preview(body2501, false, "", len([]rune(body2501))), shortEditable, true)
				ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{Code: proto.VoiceLintHardBlockCodePOLARITYFLIP}}}
				return ix
			}(),
			wantAllow: false},
		{
			name: "outward item exact proposal keeps allow with unclipped summary",
			ix: func() proto.Interaction {
				ix := outwardGateInteraction("owner_action_item", nil, "", false)
				ix.OutwardWrite = true
				ix.OwnerProposal = true
				ix.ApprovalBatchID = "batch_1"
				ix.ApprovalItemID = "item_1"
				ix.Summary = strings.Repeat("p", 3000)
				return ix
			}(),
			wantAllow:     true,
			exactProposal: true,
			wantBody:      strings.Repeat("p", 3000),
		},
		{
			name: "outward batch exact proposal keeps allow with unclipped summary",
			ix: func() proto.Interaction {
				ix := outwardGateInteraction("owner_action_batch", nil, "", false)
				ix.OutwardWrite = true
				ix.OwnerProposal = true
				ix.ApprovalBatchID = "batch_1"
				ix.Summary = strings.Repeat("q", 3000)
				return ix
			}(),
			wantAllow:     true,
			exactProposal: true,
			wantBody:      strings.Repeat("q", 3000),
		},
		{
			name: "owner proposal without batch id and without body is blocked",
			ix: func() proto.Interaction {
				ix := outwardGateInteraction("owner_action_item", nil, "", false)
				ix.OutwardWrite = true
				ix.OwnerProposal = true
				return ix
			}(),
			wantAllow: false,
		},
		{
			name: "mcp complete 1500 rune preview with 1500 rune editable payload keeps allow",
			ix: func() proto.Interaction {
				body := strings.Repeat("m", 1500)
				ix := outwardGateInteraction("ext_send_message", &proto.ApprovalMessagePreview{
					Channel: "mcp_outward", Operation: "write", TargetName: "Ext",
					Body: body, OriginalRunes: 1500,
				}, body, false)
				ix.OutwardWrite = true
				return ix
			}(),
			wantAllow: true,
		},
		{
			name: "mcp truncated preview with 1500 rune editable payload hides allow",
			ix: func() proto.Interaction {
				body := strings.Repeat("m", 1500)
				ix := outwardGateInteraction("ext_send_message", &proto.ApprovalMessagePreview{
					Channel: "mcp_outward", Operation: "write", TargetName: "Ext",
					Body: body, Truncated: true,
					TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 1501,
				}, body, false)
				ix.OutwardWrite = true
				return ix
			}(),
			wantAllow: false,
		},
		{
			name:      "non-outward card keeps allow unchanged",
			ix:        proto.Interaction{ID: "ix_bash_gate", Kind: proto.IxPermission, ToolName: "Bash", Summary: "run tests", CreatedAt: time.Now().UTC()},
			wantAllow: true,
		},
		{
			name: "non-outward field form keeps its inline allow",
			ix: proto.Interaction{
				ID: "ix_fields_gate", Kind: proto.IxPermission, ToolName: "persona_settings",
				Summary: "Change setting", CreatedAt: time.Now().UTC(),
				Fields: []proto.Field{{Key: "note", Label: "Note", Placeholder: "value"}},
			},
			wantAllow: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := outwardGateView()
			view.ExactProposal = tc.exactProposal
			js, root := parseCardMap(t, interactionCard(i18n.En, tc.ix, view))
			if hasAllowCallback(root) != tc.wantAllow {
				t.Fatalf("allow present=%v, want %v; card=%s", hasAllowCallback(root), tc.wantAllow, js)
			}
			if tc.wantAllow {
				if findFormElementByName(root, "permission", "permission_allow") == nil &&
					!strings.Contains(js, `"allow":"1"`) {
					t.Fatalf("expected an allow control: %s", js)
				}
			} else {
				if findFormElementByName(root, "permission", "permission_allow") != nil ||
					findFormElementByName(root, "permission", "permission_always") != nil {
					t.Fatalf("blocked card still renders form allow submit: %s", js)
				}
				if strings.Contains(js, `"allow":"1"`) {
					t.Fatalf("blocked card JSON still contains an allow callback: %s", js)
				}
				for _, name := range []string{"edited_text", "ack_hard_blocks", "permission_allow", "permission_always"} {
					if findFormElementByName(root, "permission", name) != nil {
						t.Fatalf("blocked card must not render %s: %s", name, js)
					}
				}
				// Deny and the open-app entry must stay.
				if !strings.Contains(js, `"allow":"0"`) {
					t.Fatalf("blocked card must keep deny: %s", js)
				}
				if !strings.Contains(js, "https://app.example.test/s/server/s_main") {
					t.Fatalf("blocked card must keep the open entry: %s", js)
				}
			}
			if tc.wantBody != "" && !strings.Contains(js, tc.wantBody) {
				t.Fatalf("card lost the visible body prefix %q: %s", tc.wantBody, js)
			}
			if tc.wantNotice != "" && !strings.Contains(js, tc.wantNotice) {
				t.Fatalf("card lost truncation notice %q: %s", tc.wantNotice, js)
			}
		})
	}
}

// TestOutwardPermissionNudgeCardsKeepOpenAndDeny verifies both the ordinary and
// deadline outward nudges keep only the open entry and Deny (no one-click Allow).
func TestOutwardPermissionNudgeCardsKeepOpenAndDeny(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := outwardGateInteraction("message_send", nil, "Status update ready for review.", true)
	ix.ID = "ix_nudge_gate"
	ix.CreatedAt = created
	ix.ExpiresAt = created.Add(15 * time.Minute)
	view := assistantwire.AskView{
		Task:      "Patrol",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://app.example.test/s/server/s_main",
	}
	s, f, now, _, _ := setupOutboundNudgeTest(t, ix, view)
	oneMin := 1
	f.answerApp(assistantwire.AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true}, NudgeAfter: &oneMin,
		}, nil
	})
	var nudgeCards []string
	postSeq := 0
	f.answerApp(assistantwire.AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if cardJSON, ok := m["card"].(string); ok {
			nudgeCards = append(nudgeCards, cardJSON)
		}
		postSeq++
		if postSeq == 1 {
			return map[string]any{"message_id": "om_nudge_ordinary"}, nil
		}
		return map[string]any{"message_id": "om_nudge_deadline"}, nil
	})

	ctx := context.Background()
	*now = now.Add(2 * time.Minute)
	s.layer.NudgeTick(ctx)
	*now = now.Add(6 * time.Minute)
	s.layer.NudgeTick(ctx)
	if len(nudgeCards) != 2 {
		t.Fatalf("posted %d nudge cards (ordinary + deadline), want 2", len(nudgeCards))
	}
	wantNote := i18n.T(i18n.En, "assistant-feishu_cards.nudge_permission_open_to_approve")
	for i, cardJSON := range nudgeCards {
		if strings.Contains(cardJSON, `"allow":"1"`) || strings.Contains(cardJSON, `"always":"1"`) {
			t.Fatalf("nudge card %d still offers allow: %s", i, cardJSON)
		}
		if !strings.Contains(cardJSON, `"allow":"0"`) {
			t.Fatalf("nudge card %d must keep deny: %s", i, cardJSON)
		}
		if !strings.Contains(cardJSON, "https://app.example.test/s/server/s_main") {
			t.Fatalf("nudge card %d must keep the open entry: %s", i, cardJSON)
		}
		if !strings.Contains(cardJSON, wantNote) {
			t.Fatalf("nudge card %d must show the open-to-approve note: %s", i, cardJSON)
		}
	}
}

// TestOutwardPermissionReviewGate exercises the click callback: an allow button
// on a card whose full body was not shown must not resolve or consume the card,
// while deny keeps working and complete/non-outward cards still approve.
func TestOutwardPermissionReviewGate(t *testing.T) {
	body2501 := strings.Repeat("b", maxMessagePreviewRunes+1)
	body1001 := strings.Repeat("c", maxEditInputRunes+1)
	openToast := i18n.T(i18n.En, "assistant-feishu_cards.outward_body_in_app")

	blocked := map[string]struct {
		ix proto.Interaction
	}{
		"2501 rune locally cut preview": {
			outwardGateInteraction("message_send", &proto.ApprovalMessagePreview{
				Channel: "message_send", Body: body2501, OriginalRunes: len([]rune(body2501)),
			}, "", false),
		},
		"upstream truncated preview": {
			outwardGateInteraction("larkx_send", &proto.ApprovalMessagePreview{
				Channel: "larkx_send", Body: strings.Repeat("d", 2000), Truncated: true,
				TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 8001,
			}, strings.Repeat("e", 100), false),
		},
		"missing preview and no editable text": {
			outwardGateInteraction("larkx_send", nil, "", false),
		},
		"editable text over 1000 runes only": {
			outwardGateInteraction("message_send", nil, body1001, false),
		},
		"owner proposal without batch id": {
			func() proto.Interaction {
				ix := outwardGateInteraction("owner_action_item", nil, "", false)
				ix.OutwardWrite = true
				ix.OwnerProposal = true
				return ix
			}(),
		},
		"mcp truncated preview hides long editable payload": {
			func() proto.Interaction {
				body := strings.Repeat("m", 1500)
				ix := outwardGateInteraction("ext_send_message", &proto.ApprovalMessagePreview{
					Channel: "mcp_outward", Body: body, Truncated: true,
					TruncationReason: proto.MessagePreviewTruncationPreview, OriginalRunes: 1501,
				}, body, false)
				ix.OutwardWrite = true
				return ix
			}(),
		},
	}

	for name, tc := range blocked {
		t.Run(name, func(t *testing.T) {
			s, c := setupCardActionTest(t, i18n.En, tc.ix)
			ev := makeCardActionEvent(t, map[string]any{
				"a":          "ix",
				"id":         tc.ix.ID,
				"allow":      "1",
				"created_at": tc.ix.CreatedAt.Format(time.RFC3339Nano),
			}, nil)
			resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_allow"})
			if err != nil {
				t.Fatalf("allow press error: %v", err)
			}
			if len(s.ch().resolved) != 0 {
				t.Fatalf("allow on an incomplete card resolved %d times: %+v", len(s.ch().resolved), s.ch().resolved)
			}
			if resp == nil || resp.Toast == nil || resp.Toast.Content != openToast {
				t.Fatalf("allow toast = %+v, want %q", resp, openToast)
			}
			b := c.fbot()
			b.mu.Lock()
			_, pending := b.cards[tc.ix.ID]
			b.mu.Unlock()
			if !pending {
				t.Fatal("blocked allow consumed the card; it must stay pending")
			}

			// Deny on the same card still records the decision and consumes it.
			denyEv := makeCardActionEvent(t, map[string]any{
				"a":          "ix",
				"id":         tc.ix.ID,
				"allow":      "0",
				"created_at": tc.ix.CreatedAt.Format(time.RFC3339Nano),
			}, nil)
			denyResp, err := c.FeishuAction(context.Background(), FeishuAction{Event: denyEv, Action: "act_deny"})
			if err != nil {
				t.Fatalf("deny press error: %v", err)
			}
			if len(s.ch().resolved) != 1 || s.ch().resolved[0].r.Allow == nil || *s.ch().resolved[0].r.Allow {
				t.Fatalf("deny did not record a rejection: %+v", s.ch().resolved)
			}
			if denyResp == nil || denyResp.Toast == nil || denyResp.Toast.Type != "success" {
				t.Fatalf("deny response = %+v, want success", denyResp)
			}
		})
	}

	allowed := map[string]proto.Interaction{
		"complete 2500 rune preview": outwardGateInteraction("message_send", &proto.ApprovalMessagePreview{
			Channel: "message_send", Body: strings.Repeat("a", maxMessagePreviewRunes),
			OriginalRunes: maxMessagePreviewRunes,
		}, "", false),
		"editable text within 1000 runes": outwardGateInteraction("message_send", nil,
			strings.Repeat("e", maxEditInputRunes), false),
		"complete 1001 preview alongside long editable text": outwardGateInteraction("message_send",
			&proto.ApprovalMessagePreview{Channel: "message_send", Body: body1001, OriginalRunes: len([]rune(body1001))},
			body1001, false),
		"non-outward card": {ID: "ix_bash_gate", Kind: proto.IxPermission, ToolName: "Bash", Summary: "run tests",
			CreatedAt: time.Now().UTC()},
		"outward item exact proposal": func() proto.Interaction {
			ix := outwardGateInteraction("owner_action_item", nil, strings.Repeat("p", 3000), false)
			ix.OutwardWrite = true
			ix.OwnerProposal = true
			ix.ApprovalBatchID = "batch_1"
			ix.ApprovalItemID = "item_1"
			return ix
		}(),
		"outward batch exact proposal": func() proto.Interaction {
			ix := outwardGateInteraction("owner_action_batch", nil, strings.Repeat("q", 3000), false)
			ix.OutwardWrite = true
			ix.OwnerProposal = true
			ix.ApprovalBatchID = "batch_1"
			return ix
		}(),
		"mcp complete 1500 preview with matching editable payload": func() proto.Interaction {
			body := strings.Repeat("m", 1500)
			ix := outwardGateInteraction("ext_send_message", &proto.ApprovalMessagePreview{
				Channel: "mcp_outward", Body: body, OriginalRunes: 1500,
			}, body, false)
			ix.OutwardWrite = true
			return ix
		}(),
	}
	for name, ix := range allowed {
		t.Run(name, func(t *testing.T) {
			s, c := setupCardActionTest(t, i18n.En, ix)
			ev := makeCardActionEvent(t, map[string]any{
				"a":          "ix",
				"id":         ix.ID,
				"allow":      "1",
				"created_at": ix.CreatedAt.Format(time.RFC3339Nano),
			}, nil)
			if _, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_allow"}); err != nil {
				t.Fatalf("allow press error: %v", err)
			}
			if len(s.ch().resolved) != 1 || s.ch().resolved[0].r.Allow == nil || !*s.ch().resolved[0].r.Allow {
				t.Fatalf("complete card must still resolve allow: %+v", s.ch().resolved)
			}
		})
	}
}

func rapidOutwardLength(rt *rapid.T, name string) int {
	switch rapid.IntRange(0, 4).Draw(rt, name+"_bucket") {
	case 0:
		return 0
	case 1:
		return rapid.IntRange(maxEditInputRunes-1, maxEditInputRunes+1).Draw(rt, name+"_edit_boundary")
	case 2:
		return rapid.IntRange(maxMessagePreviewRunes-1, maxMessagePreviewRunes+1).Draw(rt, name+"_preview_boundary")
	case 3:
		return rapid.IntRange(maxEditInputRunes+2, maxMessagePreviewRunes).Draw(rt, name+"_middle")
	default:
		return rapid.IntRange(0, maxMessagePreviewRunes+500).Draw(rt, name+"_wide")
	}
}

// TestRapidOutwardReviewGateRenderAndCallback independently checks the gate rule,
// the rendered allow control and the real card-action resolution together.
func TestRapidOutwardReviewGateRenderAndCallback(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bodyLen := rapidOutwardLength(rt, "body")
		editLen := rapidOutwardLength(rt, "edit")
		hasPreview := rapid.Bool().Draw(rt, "has_preview")
		truncated := rapid.Bool().Draw(rt, "truncated")
		senders := rapid.Bool().Draw(rt, "senders")
		exactProposal := rapid.Bool().Draw(rt, "exact_proposal")
		channel := []string{"message_send", "larkx_send", "mcp_outward"}[rapid.IntRange(0, 2).Draw(rt, "channel")]

		var preview *proto.ApprovalMessagePreview
		if hasPreview {
			preview = &proto.ApprovalMessagePreview{
				Channel:       channel,
				Operation:     "write",
				TargetName:    "Ops room",
				Body:          strings.Repeat("a", bodyLen),
				Truncated:     truncated,
				OriginalRunes: bodyLen,
			}
		}
		edit := strings.Repeat("e", editLen)
		ix := outwardGateInteraction("ext_send_message", preview, edit, senders)
		ix.OutwardWrite = true
		if exactProposal {
			ix.OwnerProposal = true
			ix.ApprovalBatchID = "batch_1"
			ix.ApprovalItemID = "item_1"
			ix.Summary = strings.Repeat("p", 300)
		}

		// Expected value is written from the product rule, not computed by
		// outwardBodyFullyVisible or another implementation under test.
		wantAllow := true
		if !exactProposal {
			switch {
			case preview != nil && preview.Truncated:
				wantAllow = false
			case preview != nil && strings.TrimSpace(preview.Body) != "":
				wantAllow = len([]rune(preview.Body)) <= maxMessagePreviewRunes
			default:
				wantAllow = strings.TrimSpace(edit) != "" &&
					len([]rune(edit)) <= maxEditInputRunes
			}
		}

		view := outwardGateView()
		view.ExactProposal = exactProposal
		_, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
		renderedAllow := hasAllowCallback(root)
		if renderedAllow != wantAllow {
			t.Fatalf("render allow=%v, want %v: bodyLen=%d editLen=%d preview=%v truncated=%v senders=%v proposal=%v",
				renderedAllow, wantAllow, bodyLen, editLen, hasPreview, truncated, senders, exactProposal)
		}

		s, c := setupCardActionTest(t, i18n.En, ix)
		form := map[string]any{}
		if senders {
			form["sender"] = string(ix.DefaultSender)
		}
		if edit != "" {
			form["edited_text"] = edit
		}
		ev := makeCardActionEvent(t, map[string]any{
			"a":          "ix",
			"id":         ix.ID,
			"allow":      "1",
			"created_at": ix.CreatedAt.Format(time.RFC3339Nano),
		}, form)
		if _, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_allow"}); err != nil {
			t.Fatalf("allow action error: %v", err)
		}
		resolved := len(s.ch().resolved)
		callbackAllow := resolved == 1 && s.ch().resolved[0].r.Allow != nil && *s.ch().resolved[0].r.Allow
		if callbackAllow != wantAllow || (wantAllow && resolved != 1) || (!wantAllow && resolved != 0) {
			t.Fatalf("callback allow=%v resolved=%d, want %v: bodyLen=%d editLen=%d preview=%v truncated=%v senders=%v proposal=%v",
				callbackAllow, resolved, wantAllow, bodyLen, editLen, hasPreview, truncated, senders, exactProposal)
		}
		if renderedAllow != callbackAllow {
			t.Fatalf("render and callback disagree: rendered=%v callback=%v", renderedAllow, callbackAllow)
		}
	})
}
