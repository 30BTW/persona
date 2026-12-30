package proto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestApprovalMessagePreviewLegacyJSONDecodes(t *testing.T) {
	var p ApprovalMessagePreview
	legacy := `{"target_name":"Ops room","target_id":"oc_ops","target_kind":"group","mentions":["Alice"],"body":"hello","truncated":true}`
	if err := json.Unmarshal([]byte(legacy), &p); err != nil {
		t.Fatal(err)
	}
	if p.TargetName != "Ops room" || p.TargetID != "oc_ops" || p.TargetKind != ApprovalMessageTargetGroup ||
		!reflect.DeepEqual(p.Mentions, []string{"Alice"}) || p.Body != "hello" || !p.Truncated {
		t.Fatalf("legacy preview = %+v", p)
	}
	if p.Channel != "" || p.Operation != "" || p.TruncationReason != "" || p.OriginalRunes != 0 || p.Editable || p.BodySHA256 != "" {
		t.Fatalf("legacy preview carried additive fields: %+v", p)
	}
}

func TestApprovalMessagePreviewTargetKindUnknownAndEmptyDecode(t *testing.T) {
	for _, raw := range []string{
		`{"target_id":"oc_ops","target_kind":""}`,
		`{"target_id":"oc_ops","target_kind":"future_kind"}`,
	} {
		var p ApprovalMessagePreview
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("preview with unknown/empty target_kind must decode: %v", err)
		}
		if p.TargetID != ApprovalMessageTargetID("oc_ops") {
			t.Fatalf("target id = %q", p.TargetID)
		}
	}
	var empty ApprovalMessagePreview
	if err := json.Unmarshal([]byte(`{"target_kind":""}`), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.TargetKind != "" {
		t.Fatalf("empty target kind = %q", empty.TargetKind)
	}
	var unknown ApprovalMessagePreview
	if err := json.Unmarshal([]byte(`{"target_kind":"future_kind"}`), &unknown); err != nil {
		t.Fatal(err)
	}
	if unknown.TargetKind != ApprovalMessageTargetKind("future_kind") {
		t.Fatalf("unknown target kind must be kept as raw string, got %q", unknown.TargetKind)
	}
}

func TestApprovalMessagePreviewAdditiveFieldsRoundTrip(t *testing.T) {
	want := ApprovalMessagePreview{
		Channel:          "message_send",
		Operation:        "send",
		TargetName:       "Ops room",
		TargetID:         "oc_ops",
		TargetKind:       ApprovalMessageTargetGroup,
		Subject:          "Release",
		ReplyTo:          "om_1",
		ReplyPreview:     "Alice: ship it",
		Mentions:         []string{"Alice"},
		Attachments:      []string{"report.pdf"},
		SenderKey:        "larkcli:bot",
		SenderLabel:      "Persona Bot",
		SenderIdentity:   "bot",
		BodyFormat:       "plain",
		Body:             "Ship the release on Friday.",
		BodySHA256:       DraftSHA256("Ship the release on Friday."),
		Editable:         true,
		Truncated:        true,
		TruncationReason: MessagePreviewTruncationPreview,
		OriginalRunes:    9001,
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		`"channel":"message_send"`, `"operation":"send"`, `"subject":"Release"`, `"reply_to":"om_1"`,
		`"reply_preview":"Alice: ship it"`, `"body_format":"plain"`, `"body_sha256":"`, `"sender_key":"larkcli:bot"`,
		`"sender_label":"Persona Bot"`, `"sender_identity":"bot"`, `"attachments":["report.pdf"]`, `"editable":true`,
		`"original_runes":9001`, `"truncation_reason":"preview_cap"`,
	} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("preview JSON missing %s: %s", key, raw)
		}
	}
	var got ApprovalMessagePreview
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}

	zero, err := json.Marshal(ApprovalMessagePreview{})
	if err != nil {
		t.Fatal(err)
	}
	if string(zero) != "{}" {
		t.Fatalf("zero preview JSON = %s, want {}", zero)
	}
}

func TestEnforceMessagePreviewReviewFloor(t *testing.T) {
	outward := func(p *ApprovalMessagePreview, editable string) Interaction {
		return Interaction{Kind: IxPermission, OutwardWrite: true, MessagePreview: p, EditableText: editable}
	}
	command := func(p *ApprovalMessagePreview, editable string) Interaction {
		ix := outward(p, editable)
		ix.GatedCommand = &GatedCommandSummary{}
		return ix
	}
	for name, tc := range map[string]struct {
		ix   Interaction
		want bool
	}{
		"absent preview":                    {outward(nil, ""), true},
		"empty body":                        {outward(&ApprovalMessagePreview{Body: "  "}, ""), true},
		"truncated preview":                 {outward(&ApprovalMessagePreview{Body: "hi", Truncated: true}, ""), true},
		"full preview":                      {outward(&ApprovalMessagePreview{Body: "hi"}, ""), false},
		"absent preview with edit":          {outward(nil, "draft"), false},
		"blank body with edit":              {outward(&ApprovalMessagePreview{Body: "  "}, "draft"), false},
		"command missing preview with edit": {command(nil, "draft"), true},
		"command blank body with edit":      {command(&ApprovalMessagePreview{Body: "  "}, "draft"), true},
		"command complete body":             {command(&ApprovalMessagePreview{Body: "hi"}, "draft"), false},
		"truncated with edit":               {outward(&ApprovalMessagePreview{Body: "hi", Truncated: true}, "draft"), true},
		"non outward card":                  {Interaction{Kind: IxPermission, MessagePreview: nil}, false},
		"outward channel without flag":      {Interaction{Kind: IxPermission, ToolName: "message_send"}, true},
		"larkx channel without flag":        {Interaction{Kind: IxPermission, ToolName: "larkx_send"}, true},
		"truncated channel without flag": {Interaction{Kind: IxPermission, ToolName: "larkx_send",
			MessagePreview: &ApprovalMessagePreview{Channel: "larkx_send", Body: "hi", Truncated: true}}, true},
		"full channel without flag": {Interaction{Kind: IxPermission, ToolName: "message_send",
			MessagePreview: &ApprovalMessagePreview{Channel: "message_send", Body: "hi"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			ix := tc.ix
			ix.EnforceMessagePreviewReviewFloor()
			ix.EnforceMessagePreviewReviewFloor()
			if ix.RequiresReview != tc.want {
				t.Fatalf("RequiresReview = %v, want %v", ix.RequiresReview, tc.want)
			}
		})
	}
}

func TestAutonomousAllowedBlocksEveryoneMentionAndUnusablePreview(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	yes := true
	res := Resolution{Allow: &yes, AnsweredBy: AnsweredByAssistant, Reason: "autonomous"}
	full := func(channel, body string, mentions ...string) *ApprovalMessagePreview {
		return &ApprovalMessagePreview{Channel: channel, Operation: "send", Body: body, Mentions: mentions}
	}
	cases := map[string]Interaction{
		"cjk_all":                  {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "hello", "\u6240\u6709\u4eba")},
		"cjk_members":              {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "hello", "\u5168\u4f53\u6210\u5458")},
		"cjk_traditional":          {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "hello", "\u5168\u54e1")},
		"english_all":              {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "hello", "@all")},
		"english_everyone":         {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "hello", "everyone")},
		"unicode_ellipsis":         {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "hello", "Alice\u2026")},
		"ascii_ellipsis":           {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "hello", "Alice...")},
		"body_tag":                 {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", `<at user_id="all">Everyone</at>`)},
		"body_plain_all":           {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "Heads up @all please check")},
		"body_plain_all_period":    {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "Heads up @all.")},
		"body_plain_all_after_cjk": {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "请@all确认")},
		"body_plain_cjk":           {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "@所有人 请确认一下")},
		"body_plain_cjk_no_space":  {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "麻烦@所有人确认")},
		"body_plain_jp_no_space":   {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: full("larkx_send", "確認@全員お願いします")},
		"edit_plain_cjk":           {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), EditableText: "通知 @所有人 明天发布", MessagePreview: full("larkx_send", "send update")},
		"truncated":                {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: &ApprovalMessagePreview{Channel: "larkx_send", Body: "hello", Truncated: true}},
		"missing_preview":          {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute)},
		"blank_body":               {Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute), MessagePreview: &ApprovalMessagePreview{Channel: "larkx_send", Body: "  "}},
		"message_send_all": {Kind: IxPermission, ToolName: "message_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute),
			SenderOptions: []SenderOption{{Key: "larkcli:bot", Identity: OutboundIdentityBot}}, DefaultSender: "larkcli:bot",
			MessagePreview: full("message_send", "hello", "\u6240\u6709\u4eba")},
	}
	for name, ix := range cases {
		t.Run(name, func(t *testing.T) {
			if AutonomousApprovalEligible(ix) || AutonomousAllowed(ix, res, now) {
				t.Fatalf("autonomous approval allowed %s: %+v", name, ix.MessagePreview)
			}
		})
	}
	clean := Interaction{Kind: IxPermission, ToolName: "larkx_send", OutwardWrite: true, ExpiresAt: now.Add(time.Minute),
		MessagePreview: full("larkx_send", "hello ops@all.example.com and @allan", "Alice")}
	if !AutonomousApprovalEligible(clean) || !AutonomousAllowed(clean, res, now) {
		t.Fatal("clean full preview with no everyone mention should remain autonomously eligible")
	}
}
