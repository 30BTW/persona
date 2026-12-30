package outwardwrite_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extmgr/outwardwrite"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type memSettings struct {
	vals map[string][]byte
	err  error
}

func (m memSettings) Setting(_ context.Context, key string, out any) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	raw, ok := m.vals[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func TestCanAutoApproveAndAuthorizeApply(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	yes := true
	autoRes := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	userRes := proto.Resolution{Allow: &yes}
	preview, complete := outwardwrite.Preview("exampleim_send", "Example IM", json.RawMessage(`{"to":"design","text":"hi"}`), []string{"text"}, "text")
	if !complete || preview == nil {
		t.Fatalf("Preview = %+v, complete=%v", preview, complete)
	}
	card := proto.Interaction{
		ID:             "ix_1",
		Kind:           proto.IxPermission,
		ToolName:       "exampleim_send",
		OutwardWrite:   true,
		RequiresReview: true,
		MessagePreview: preview,
		ExpiresAt:      now.Add(5 * time.Minute),
	}

	if outwardwrite.CanAutoApprove(t.Context(), nil) {
		t.Fatal("nil store must fail closed")
	}
	if outwardwrite.CanAutoApprove(t.Context(), memSettings{}) {
		t.Fatal("default unset settings must fail closed")
	}
	if outwardwrite.CanAutoApprove(t.Context(), memSettings{err: errors.New("db down")}) {
		t.Fatal("store error must fail closed")
	}
	offOnly := memSettings{vals: map[string][]byte{settings.OutboundUserConfirmKey: []byte(`false`)}}
	if !outwardwrite.CanAutoApprove(t.Context(), offOnly) {
		t.Fatal("outbound_user_confirm=false with default preview on should allow")
	}
	previewOff := memSettings{vals: map[string][]byte{
		settings.OutboundUserConfirmKey: []byte(`false`),
		"assistant":                     []byte(`{"approval_inline_preview":false}`),
	}}
	if outwardwrite.CanAutoApprove(t.Context(), previewOff) {
		t.Fatal("approval_inline_preview=false must fail closed")
	}

	// Owner approval always succeeds even under default settings.
	if auto, err := outwardwrite.AuthorizeApply(t.Context(), memSettings{}, card, userRes, now); err != nil || auto {
		t.Fatalf("userRes = auto:%v err:%v, want false/nil", auto, err)
	}
	// Autonomous resolution refused by default, allowed when confirm=false + preview on.
	if _, err := outwardwrite.AuthorizeApply(t.Context(), memSettings{}, card, autoRes, now); err == nil {
		t.Fatal("autoRes must be refused under default confirm=true")
	}
	if auto, err := outwardwrite.AuthorizeApply(t.Context(), offOnly, card, autoRes, now); err != nil || !auto {
		t.Fatalf("autoRes with confirm=false = auto:%v err:%v, want true/nil", auto, err)
	}
	if _, err := outwardwrite.AuthorizeApply(t.Context(), previewOff, card, autoRes, now); err == nil {
		t.Fatal("autoRes with preview off must be refused")
	}
}

func TestPreviewFlagsEveryoneAndBuildAuditRowDistinguishesAutonomous(t *testing.T) {
	p, complete := outwardwrite.Preview("mcptest_mail", "MCP Test", json.RawMessage(`{"subject":"Quick sync","body":"@所有人 请确认"}`), []string{"subject", "body"}, "subject")
	if !complete || !proto.MessagePreviewMentionsEveryone(p) {
		t.Fatalf("expected Preview to flag everyone mention from non-editable field, got %+v complete=%v", p, complete)
	}
	if pEmpty, ok := outwardwrite.Preview("mcptest_send", "MCP Test", json.RawMessage(`{"to":"design"}`), []string{"text"}, ""); !ok || pEmpty != nil {
		t.Fatalf("empty text Preview = %+v complete=%v, want nil/true", pEmpty, ok)
	}
	if pIncomp, ok := outwardwrite.Preview("mcptest_send", "MCP Test", json.RawMessage(`{"body":{"nested":"x"}}`), []string{"body"}, ""); ok || pIncomp == nil || !pIncomp.Truncated {
		t.Fatalf("incomplete Preview = %+v complete=%v, want truncated/false", pIncomp, ok)
	}
	if !outwardwrite.MentionsEveryone("ping @all") || outwardwrite.MentionsEveryone("ops@all.example.com") {
		t.Fatal("MentionsEveryone boundary check failed")
	}

	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	autoRow := outwardwrite.BuildAuditRow("ix_auto", "srv", "main-1", "mcptest", "mcptest_send",
		"Plan B.", "Plan B.", "", connectorwire.SentOriginAPI, nil, "", proto.ToneCardRef{}, now, true)
	var through map[string]any
	if err := json.Unmarshal(autoRow.LetThrough, &through); err != nil || through["kind"] != "autonomous" || through["interaction_id"] != nil {
		t.Fatalf("autonomous let_through = %s, err=%v", autoRow.LetThrough, err)
	}
	if autoRow.Authored != proto.SentAuthoredModel {
		t.Fatalf("autonomous authored = %q, want model", autoRow.Authored)
	}

	cardRow := outwardwrite.BuildAuditRow("ix_card", "srv", "main-1", "mcptest", "mcptest_send",
		"Plan B2.", "Plan B.", "Plan B.", connectorwire.SentOriginAPI, nil, "", proto.ToneCardRef{}, now, false)
	var cardThrough map[string]any
	if err := json.Unmarshal(cardRow.LetThrough, &cardThrough); err != nil || cardThrough["kind"] != "card" || cardThrough["interaction_id"] != "ix_card" {
		t.Fatalf("card let_through = %s, err=%v", cardRow.LetThrough, err)
	}
	if cardRow.Authored != proto.SentAuthoredModelEdited {
		t.Fatalf("card authored = %q, want model_edited", cardRow.Authored)
	}
}

func TestPreviewEditEligibility(t *testing.T) {
	cases := []struct {
		name                   string
		fields, editableFields []string
		args                   string
		wantField, wantText    string
		wantComplete           bool
		wantEditable           bool
		wantOriginal           int
	}{
		{"single top-level", []string{"text"}, []string{"text"}, `{"text":"甲"}`, "text", "甲", true, true, len([]rune("甲"))},
		{"two top-level", []string{"subject", "body"}, []string{"subject", "body"}, `{"subject":"标题","body":"正文"}`, "", "", true, false, len([]rune("标题\n正文"))},
		{"top-level plus nested", []string{"text", "payload.body"}, []string{"text"}, `{"text":"甲","payload":{"body":"乙"}}`, "", "", true, false, len([]rune("甲\n乙"))},
		{"nested only", []string{"payload.body"}, nil, `{"payload":{"body":"乙"}}`, "", "", true, false, len([]rune("乙"))},
		{"array only", []string{"blocks[].text"}, nil, `{"blocks":[{"text":"乙"}]}`, "", "", true, false, len([]rune("乙"))},
		{"blank other field", []string{"subject", "body"}, []string{"subject", "body"}, `{"subject":"标题","body":"  "}`, "subject", "标题", true, true, len([]rune("标题"))},
		{"incomplete", []string{"text", "body"}, []string{"text", "body"}, `{"text":"甲","body":{"x":1}}`, "", "", false, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			preview, complete, gotField, gotText := outwardwrite.PreviewWithEdit("tool", "Ext", json.RawMessage(tc.args), tc.fields, tc.editableFields)
			if complete != tc.wantComplete || gotField != tc.wantField || gotText != tc.wantText {
				t.Fatalf("edit field=%q text=%q complete=%v, want field=%q text=%q complete=%v", gotField, gotText, complete, tc.wantField, tc.wantText, tc.wantComplete)
			}
			if preview == nil || preview.Editable != tc.wantEditable || preview.OriginalRunes != tc.wantOriginal {
				t.Fatalf("preview=%+v want editable=%v original=%d", preview, tc.wantEditable, tc.wantOriginal)
			}
		})
	}
}

func TestRapidPreviewEditMatchesBody(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fields := []string{"text"}
		values := map[string]string{"text": rapid.StringMatching(`[A-Za-z0-9 ]{1,20}`).Draw(rt, "text")}
		if rapid.IntRange(1, 2).Draw(rt, "count") == 2 {
			fields = append(fields, "subject")
			values["subject"] = rapid.StringMatching(`[A-Za-z0-9 ]{1,20}`).Draw(rt, "subject")
		}
		raw, err := json.Marshal(values)
		if err != nil {
			rt.Fatal(err)
		}
		preview, complete, _, text := outwardwrite.PreviewWithEdit("tool", "Ext", raw, fields, fields)
		if text != "" {
			if !complete || !preview.Editable || text != preview.Body {
				rt.Fatalf("edit text=%q preview=%+v complete=%v", text, preview, complete)
			}
		}
	})
}

func TestConnectorPrivacyTextMergesPreviewOnlyAndExpandedBodies(t *testing.T) {
	for _, tc := range []struct {
		name     string
		argsText string
		preview  *proto.ApprovalMessagePreview
		want     string
	}{
		{"nil_preview", "hello", nil, "hello"},
		{"same_body_not_duplicated", "hello", &proto.ApprovalMessagePreview{Body: "hello"}, "hello"},
		{"preview_only_subject_and_body", "", &proto.ApprovalMessagePreview{Subject: "Ref", Body: "forwarded body"}, "Ref\nforwarded body"},
		{"expanded_preview_appended", "note", &proto.ApprovalMessagePreview{Subject: "Ref", Body: "forwarded body"}, "note\nRef\nforwarded body"},
		{"blank_preview_ignored", "", &proto.ApprovalMessagePreview{Subject: " ", Body: "\t"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := outwardwrite.ConnectorPrivacyText(tc.argsText, tc.preview); got != tc.want {
				t.Fatalf("ConnectorPrivacyText(%q, %+v) = %q, want %q", tc.argsText, tc.preview, got, tc.want)
			}
		})
	}
}
