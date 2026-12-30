package outwardwrite_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

func TestConnectorWaitResultDistinguishesErrorsFromUnansweredCard(t *testing.T) {
	const (
		tool       = "samplebook_rule_import"
		denied     = "The user declined samplebook_rule_import."
		unanswered = "Nobody answered the confirmation card on the phone (it was closed without a choice): samplebook_rule_import did not run."
	)
	timeoutRes := proto.TextResult("context deadline exceeded", true)
	rateLimitedRes := proto.ErrorResult(proto.ToolErrorRateLimited, "slow down", 12)
	type waitCase struct {
		outcomeText             string
		err                     error
		callerErr               error
		refusedWithoutCard      bool
		outcomeNotApplied       bool
		cardRegistered          bool
		cardRegistrationUnknown bool
		offline                 bool
		notApplied              bool
		uncertainResult         *proto.ToolResult
	}
	for _, tc := range []struct {
		name           string
		in             waitCase
		wantKind       string
		wantRetryAfter int
		wantRelease    bool
		wantSubstrs    []string
		forbidSubs     []string
	}{
		{
			name:        "pre_card_error_never_reports_unanswered",
			in:          waitCase{err: errors.New("the operation was not applied: owner confirmation is required"), notApplied: true},
			wantRelease: true,
			wantSubstrs: []string{"No confirmation card was shown."},
			forbidSubs:  []string{"Nobody answered the confirmation card"},
		},
		{
			name:        "assistant_offline_reports_unavailable",
			in:          waitCase{err: errors.New("assistant offline"), offline: true, notApplied: true},
			wantKind:    proto.ToolErrorUnavailable,
			wantRelease: true,
			wantSubstrs: []string{"No confirmation card was shown."},
			forbidSubs:  []string{"Nobody answered the confirmation card"},
		},
		{
			name:        "approved_claim_not_applied_never_reports_unanswered_or_releases",
			in:          waitCase{outcomeText: "The approved change was not started: durable approval is no longer claimable (cancelled). Nothing was applied.", outcomeNotApplied: true, cardRegistered: true},
			wantRelease: false,
			wantSubstrs: []string{"The approved change was not started"},
			forbidSubs:  []string{"Nobody answered", "No confirmation card was shown."},
		},
		{
			name:        "post_approval_not_applied_after_card_does_not_claim_no_card_or_release",
			in:          waitCase{err: errors.New("the operation was not applied: payload changed"), cardRegistered: true, notApplied: true},
			wantRelease: false,
			wantSubstrs: []string{"did not run: the operation was not applied: payload changed."},
			forbidSubs:  []string{"No confirmation card was shown.", "Nobody answered"},
		},
		{
			name:        "apply_timeout_uncertain_preserves_diagnostic_and_never_releases",
			in:          waitCase{outcomeText: "The owner allowed the change, but its execution outcome is uncertain: context deadline exceeded. Check the current state before retrying; do not assume it applied or that nothing changed.", err: context.DeadlineExceeded, cardRegistered: true, uncertainResult: &timeoutRes},
			wantRelease: false,
			wantSubstrs: []string{"execution outcome is uncertain", "context deadline exceeded"},
			forbidSubs:  []string{"did not run", "No confirmation card was shown.", "Nobody answered"},
		},
		{
			name:           "apply_uncertain_preserves_structured_error_kind_and_retry_after",
			in:             waitCase{outcomeText: "The owner allowed the change, but its execution outcome is uncertain.", err: errors.New("rpc rate limit"), cardRegistered: true, uncertainResult: &rateLimitedRes},
			wantKind:       proto.ToolErrorRateLimited,
			wantRetryAfter: 12,
			wantRelease:    false,
			wantSubstrs:    []string{"execution outcome is uncertain", "slow down"},
			forbidSubs:     []string{"did not run", "No confirmation card was shown.", "Nobody answered"},
		},
		{
			name:        "post_approval_uncertain_preserves_outcome_text_and_never_releases",
			in:          waitCase{outcomeText: "Approval execution status is uncertain (executing); check destination before retrying.", err: errors.New("execution uncertain: durable approval state is executing"), cardRegistered: true},
			wantRelease: false,
			wantSubstrs: []string{"Approval execution status is uncertain"},
			forbidSubs:  []string{"did not run", "No confirmation card was shown.", "Nobody answered"},
		},
		{
			name:        "unwrapped_error_without_outcome_text_reports_uncertain_and_never_releases",
			in:          waitCase{err: errors.New("execution uncertain: durable approval state is failed"), cardRegistered: true},
			wantRelease: false,
			wantSubstrs: []string{"execution outcome is uncertain"},
			forbidSubs:  []string{"did not run", "No confirmation card was shown.", "Nobody answered"},
		},
		{
			name:        "refused_without_card_burst_never_reports_unanswered",
			in:          waitCase{outcomeText: "Card burst limit reached: confirmation request was refused.", refusedWithoutCard: true},
			wantRelease: true,
			wantSubstrs: []string{"Card burst limit reached"},
			forbidSubs:  []string{"Nobody answered"},
		},
		{
			name:        "caller_canceled_after_registration_reports_withdrawn_unanswered",
			in:          waitCase{err: context.Canceled, callerErr: context.Canceled, cardRegistered: true},
			wantKind:    proto.ToolErrorUnanswered,
			wantRelease: false,
			wantSubstrs: []string{"withdrawn before anyone answered it"},
		},
		{
			name:        "caller_canceled_before_registration_reports_cancelled_without_card",
			in:          waitCase{err: context.Canceled, callerErr: context.Canceled},
			wantRelease: true,
			wantSubstrs: []string{"cancelled before a confirmation card was shown"},
			forbidSubs:  []string{"withdrawn", "Nobody answered"},
		},
		{
			name:        "legacy_ask_unknown_registration_cancel_never_claims_no_card_or_releases",
			in:          waitCase{err: context.Canceled, callerErr: context.Canceled, cardRegistrationUnknown: true},
			wantRelease: false,
			wantSubstrs: []string{"cancelled while waiting for confirmation"},
			forbidSubs:  []string{"No confirmation card was shown.", "withdrawn", "Nobody answered"},
		},
		{
			name:        "legacy_ask_unknown_registration_error_never_claims_no_card_or_releases",
			in:          waitCase{err: errors.New("legacy ask failed"), notApplied: true, cardRegistrationUnknown: true},
			wantRelease: false,
			wantSubstrs: []string{"did not run: legacy ask failed."},
			forbidSubs:  []string{"No confirmation card was shown.", "Nobody answered"},
		},
		{
			name:        "owner_declined_preserved",
			in:          waitCase{outcomeText: denied + " Owner note: not now.", cardRegistered: true},
			wantKind:    proto.ToolErrorDeclined,
			wantRelease: false,
			wantSubstrs: []string{denied},
		},
		{
			name:        "legitimate_unanswered_preserved",
			in:          waitCase{outcomeText: unanswered, cardRegistered: true},
			wantKind:    proto.ToolErrorUnanswered,
			wantRelease: false,
			wantSubstrs: []string{"Nobody answered the confirmation card"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in
			res, release := outwardwrite.ConnectorWaitResult(
				tool, in.outcomeText, denied, unanswered,
				in.err, in.callerErr,
				in.refusedWithoutCard, in.outcomeNotApplied, in.cardRegistered, in.cardRegistrationUnknown,
				in.offline, in.notApplied, in.uncertainResult,
			)
			if !res.IsError || res.ErrorKind != tc.wantKind || res.RetryAfter != tc.wantRetryAfter || release != tc.wantRelease {
				t.Fatalf("got (IsError=%v, Kind=%q, RetryAfter=%d, release=%v), want (true, %q, %d, %v)", res.IsError, res.ErrorKind, res.RetryAfter, release, tc.wantKind, tc.wantRetryAfter, tc.wantRelease)
			}
			text := res.Content[0].Text
			for _, want := range tc.wantSubstrs {
				if !strings.Contains(text, want) {
					t.Fatalf("text = %q, want substring %q", text, want)
				}
			}
			for _, forbid := range tc.forbidSubs {
				if strings.Contains(text, forbid) {
					t.Fatalf("text = %q, must not contain %q", text, forbid)
				}
			}
		})
	}
	if got := outwardwrite.WaitErrorVerb(true, false); got != "did not run" {
		t.Fatalf("WaitErrorVerb(true,false) = %q", got)
	}
	if got := outwardwrite.WaitErrorVerb(false, false); !strings.Contains(got, "uncertain") {
		t.Fatalf("WaitErrorVerb(false,false) = %q, want uncertain", got)
	}
}
