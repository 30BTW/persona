package briefs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
)

func TestParseOriginChannelAndAllowlist(t *testing.T) {
	known := KnownOriginChannels([]channel.View{
		{ID: "wechat", Source: channel.SourcePlugin, Kind: channel.KindIM},
		{ID: "larkx", Source: channel.SourcePlugin, Kind: channel.KindMention},
		{ID: "web", Source: channel.SourcePlugin, Kind: channel.KindIM},
		{ID: "deadbeef", Source: channel.SourcePlugin, Kind: channel.KindIM}, // 8-hex UUID prefix is invalid
		{ID: "telegram", Source: channel.SourcePlugin, Kind: channel.KindIM},
	})
	for _, tc := range []struct {
		name      string
		clientID  string
		wantCh    string
		wantMsgID string
	}{
		{name: "feishu DM", clientID: "feishu-om_abc123", wantCh: channel.Feishu, wantMsgID: "om_abc123"},
		{name: "plugin IM channel", clientID: "wechat-wx_99", wantCh: "wechat", wantMsgID: "wx_99"},
		{name: "second plugin IM channel", clientID: "telegram-tg_42", wantCh: "telegram", wantMsgID: "tg_42"},
		{name: "mention plugin excluded", clientID: "larkx-om_1", wantCh: "", wantMsgID: ""},
		{name: "app excluded", clientID: "app-msg1", wantCh: "", wantMsgID: ""},
		{name: "web excluded", clientID: "web-msg1", wantCh: "", wantMsgID: ""},
		{name: "voice excluded", clientID: "voice-msg1", wantCh: "", wantMsgID: ""},
		{name: "siri excluded", clientID: "siri-msg1", wantCh: "", wantMsgID: ""},
		{name: "watch excluded", clientID: "watch-msg1", wantCh: "", wantMsgID: ""},
		{name: "lark_agent excluded", clientID: "lark_agent-om_1", wantCh: "", wantMsgID: ""},
		{name: "app UUID excluded", clientID: "550e8400-e29b-41d4-a716-446655440000", wantCh: "", wantMsgID: ""},
		{name: "empty message id rejected", clientID: "feishu-", wantCh: "", wantMsgID: ""},
		{name: "whitespace message id rejected", clientID: "feishu-   ", wantCh: "", wantMsgID: ""},
		{name: "empty client id", clientID: "", wantCh: "", wantMsgID: ""},
		{name: "unknown channel excluded", clientID: "slack-m1", wantCh: "", wantMsgID: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, msgID := ParseOriginChannel(tc.clientID, known)
			if ch != tc.wantCh || msgID != tc.wantMsgID {
				t.Fatalf("ParseOriginChannel(%q) = (%q, %q), want (%q, %q)", tc.clientID, ch, msgID, tc.wantCh, tc.wantMsgID)
			}
		})
	}
	// Defensive check: non-IM reserved names are rejected even if explicitly passed in known.
	for _, bad := range []string{"app-1", "web-1", "voice-1", "siri-1", "watch-1", "lark_agent-1"} {
		ch, msgID := ParseOriginChannel(bad, []string{"app", "web", "voice", "siri", "watch", "lark_agent"})
		if ch != "" || msgID != "" {
			t.Fatalf("ParseOriginChannel(%q) must reject non-IM channel, got (%q, %q)", bad, ch, msgID)
		}
	}
}

func TestNeedsChannelLookup(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"", false},
		{"feishu-om_1", false},
		{"app-1", false},
		{"web-1", false},
		{"voice-1", false},
		{"siri-1", false},
		{"watch-1", false},
		{"lark_agent-1", false},
		{"550e8400-e29b-41d4-a716-446655440000", false},
		{"wechat-", false},
		{"wechat-msg_1", true},
		{"telegram-123", true},
	} {
		if got := NeedsChannelLookup(tc.id); got != tc.want {
			t.Errorf("NeedsChannelLookup(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestOwnerRequestGroupTopicAndOriginChannel(t *testing.T) {
	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	known := KnownOriginChannels(nil)

	dmRaw := "<persona-context kind=\"context\" title=\"Lark bot\" url=\"\">\nThe user sent this private message to the Persona bot on Lark.\n</persona-context>\nPlease investigate the latency spike"
	req := OwnerRequest("Please investigate the latency spike", now, "main", "m1", "feishu-om_dm_1", dmRaw, known)
	if req.Channel != channel.Feishu || req.ChannelMessageID != "om_dm_1" {
		t.Fatalf("DM OwnerRequest = (%q, %q), want (feishu, om_dm_1)", req.Channel, req.ChannelMessageID)
	}

	// Group topic framing must not be recorded as private DM origin.
	for _, topicRaw := range []string{
		"<persona-context kind=\"context\" title=\"Lark bot\" url=\"\">\nThe user replied to this message in a Lark group topic.\n</persona-context>\nCheck this",
		"<persona-context kind=\"context\" title=\"飞书机器人\" url=\"\">\n用户在飞书群里的话题里回复了这条消息。\n</persona-context>\n帮我看下", // i18n-ignore: exact prompt framing fixture
		"<persona-context kind=\"context\" title=\"Lark ボット\" url=\"\">\nユーザーが Lark のグループトピックでこのメッセージに返信しました。\n</persona-context>\n確認して",
	} {
		topicReq := OwnerRequest("Check this", now, "main", "m2", "feishu-om_grp_1", topicRaw, known)
		if topicReq.Channel != "" || topicReq.ChannelMessageID != "" {
			t.Fatalf("group topic request must not record DM origin, got (%q, %q)", topicReq.Channel, topicReq.ChannelMessageID)
		}
	}

	// User body quoting group-topic prose outside <persona-context> is still treated as a normal DM.
	userBodyRaw := "<persona-context kind=\"context\" title=\"Lark bot\" url=\"\">\nThe user sent this private message to the Persona bot on Lark.\n</persona-context>\nWhy does it say replied to this message in a Lark group topic?"
	bodyReq := OwnerRequest("Why does it say replied to this message in a Lark group topic?", now, "main", "m3", "feishu-om_dm_2", userBodyRaw, known)
	if bodyReq.Channel != channel.Feishu || bodyReq.ChannelMessageID != "om_dm_2" {
		t.Fatalf("DM quoting topic phrase = (%q, %q), want (feishu, om_dm_2)", bodyReq.Channel, bodyReq.ChannelMessageID)
	}

	// OriginChannel requires OwnerAsked: excludes routine, leader, assistant, and external supervision.
	for _, tc := range []struct {
		name   string
		brief  TaskBrief
		wantCh string
	}{
		{name: "owner feishu", brief: TaskBrief{BriefRecord: BriefRecord{StartedBy: ByOwner, Request: req}}, wantCh: channel.Feishu},
		{name: "external supervision excluded", brief: TaskBrief{BriefRecord: BriefRecord{StartedBy: ByOwner, Request: &BriefRequest{
			Text: ExternalSupervisionPrefix + " status", Channel: channel.Feishu, ChannelMessageID: "om_1"}}}, wantCh: ""},
		{name: "routine excluded", brief: TaskBrief{BriefRecord: BriefRecord{StartedBy: ByRoutine, Request: req}}, wantCh: ""},
		{name: "leader excluded", brief: TaskBrief{BriefRecord: BriefRecord{StartedBy: ByLeader, Request: req}}, wantCh: ""},
		{name: "assistant excluded", brief: TaskBrief{BriefRecord: BriefRecord{StartedBy: ByAssistant, Request: req}}, wantCh: ""},
		{name: "non-IM app excluded", brief: TaskBrief{BriefRecord: BriefRecord{StartedBy: ByOwner, Request: &BriefRequest{
			Text: "hi", Channel: channel.App, ChannelMessageID: "m1"}}}, wantCh: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, _ := OriginChannel(tc.brief)
			if ch != tc.wantCh {
				t.Fatalf("OriginChannel = %q, want %q", ch, tc.wantCh)
			}
		})
	}
}

func TestBriefRequestOriginJSONRoundTripAndBackwardCompat(t *testing.T) {
	// Older stored briefs without channel fields decode cleanly.
	legacy := `{"text":"old request","at":"2026-12-20T00:00:00Z","conversation":"main","message_id":"m0"}`
	var decoded BriefRequest
	if err := json.Unmarshal([]byte(legacy), &decoded); err != nil {
		t.Fatalf("unmarshal legacy BriefRequest: %v", err)
	}
	if decoded.Channel != "" || decoded.ChannelMessageID != "" {
		t.Fatalf("legacy request unexpectedly populated channel fields: %+v", decoded)
	}

	// New fields round-trip and omit when empty.
	rawEmpty, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(rawEmpty) != legacy {
		t.Fatalf("empty origin fields should be omitted, got %s", rawEmpty)
	}
	withOrigin := decoded
	withOrigin.Channel, withOrigin.ChannelMessageID = channel.Feishu, "om_roundtrip"
	rawOrigin, err := json.Marshal(withOrigin)
	if err != nil {
		t.Fatal(err)
	}
	var back BriefRequest
	if err := json.Unmarshal(rawOrigin, &back); err != nil {
		t.Fatal(err)
	}
	if back.Channel != channel.Feishu || back.ChannelMessageID != "om_roundtrip" {
		t.Fatalf("round-trip lost origin: %+v", back)
	}
}
