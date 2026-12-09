package outboundvoice

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestClassifyOriginKind(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		scenario string
		isInbox  bool
		isMain   bool
		isLeader bool
		want     connectorwire.SentOriginKind
	}{
		{"user direct desktop beats inbox/main", "user_direct", "inbox_reply", true, true, false, connectorwire.SentOriginDesktop},
		{"inbox session", "card", "assistant_message", true, false, false, connectorwire.SentOriginInboxAgent},
		{"inbox_reply scenario", "standing_authorization", "inbox_reply", false, false, false, connectorwire.SentOriginInboxAgent},
		{"main session", "card", "assistant_message", false, true, false, connectorwire.SentOriginMain},
		{"leader session", "card", "assistant_message", false, false, true, connectorwire.SentOriginLeader},
		{"other api session", "card", "assistant_message", false, false, false, connectorwire.SentOriginAPI},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyOriginKind(tc.kind, tc.scenario, tc.isInbox, tc.isMain, tc.isLeader); got != tc.want {
				t.Fatalf("ClassifyOriginKind = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsBotIdentitySend(t *testing.T) {
	cases := []struct {
		name string
		row  connectorwire.SentAsUser
		want bool
	}{
		{
			name: "explicit target identity bot",
			row:  connectorwire.SentAsUser{Connector: "larkcli", Target: json.RawMessage(`{"chat":"oc_1","identity":"bot"}`)},
			want: true,
		},
		{
			name: "uppercase target identity BOT",
			row:  connectorwire.SentAsUser{Connector: "extim", Target: json.RawMessage(`{"chat":"c1","identity":"BOT"}`)},
			want: true,
		},
		{
			name: "bot_dm chat_scope",
			row:  connectorwire.SentAsUser{Connector: "extim", Target: json.RawMessage(`{"chat":"c1","identity":"user","chat_scope":"bot_dm"}`)},
			want: true,
		},
		{
			name: "selected_sender larkcli:bot even if target identity corrupted",
			row: connectorwire.SentAsUser{
				Connector:  "larkcli",
				Target:     json.RawMessage(`{"chat":"oc_1","identity":"user"}`),
				LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"larkcli:bot","edited_from":"old"}`),
			},
			want: true,
		},
		{
			name: "selected_sender extim:bot:acct1",
			row: connectorwire.SentAsUser{
				Connector:  "extim",
				Target:     json.RawMessage(`{"chat":"c1","identity":"user"}`),
				LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"extim:bot:acct1"}`),
			},
			want: true,
		},
		{
			name: "larkcli without identity defaults to bot fail-closed",
			row:  connectorwire.SentAsUser{Connector: "larkcli", Target: json.RawMessage(`{"chat":"oc_1"}`)},
			want: true,
		},
		{
			name: "larkcli with explicit user identity",
			row: connectorwire.SentAsUser{
				Connector:  "larkcli",
				Target:     json.RawMessage(`{"chat":"oc_1","identity":"user"}`),
				LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"larkcli:user"}`),
			},
			want: false,
		},
		{
			name: "larkcli with sender_identity user and omitted identity",
			row: connectorwire.SentAsUser{
				Connector: "larkcli",
				Target:    json.RawMessage(`{"chat":"oc_1","sender_identity":"user"}`),
			},
			want: false,
		},
		{
			name: "larkcli with sender_identity bot",
			row: connectorwire.SentAsUser{
				Connector: "larkcli",
				Target:    json.RawMessage(`{"chat":"oc_1","sender_identity":"bot"}`),
			},
			want: true,
		},
		{
			name: "lark node gate proxy send without target identity is user",
			row: connectorwire.SentAsUser{
				Connector:  "lark",
				Target:     json.RawMessage(`{"method":"POST","path":"/conversations/f_1/messages","conversation":"f_1"}`),
				LetThrough: json.RawMessage(`{"kind":"card","interaction_id":"ix_1"}`),
			},
			want: false,
		},
		{
			name: "mail send with user identity",
			row: connectorwire.SentAsUser{
				Connector: "mail",
				Target:    json.RawMessage(`{"to":["alex@example.com"],"identity":"user"}`),
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsBotIdentitySend(tc.row); got != tc.want {
				t.Fatalf("IsBotIdentitySend = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStampSentVoiceMetaUserAndBotIsolation(t *testing.T) {
	rep := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangZh,
		HardBlocks: []proto.VoiceLintHardBlock{
			{Code: proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT, Msg: "offer"},
		},
	}

	// User send gets all observability and voice pipeline fields.
	userRow := connectorwire.SentAsUser{
		Connector:  "larkcli",
		Text:       "收到，我看下", // i18n-ignore: Chinese language detection test input
		Target:     json.RawMessage(`{"chat":"oc_1","identity":"user"}`),
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"larkcli:user"}`),
	}
	StampSentVoiceMeta(&userRow, "user", connectorwire.SentOriginMain, " node-1 ", connectorwire.VoiceTierA, rep, proto.VoiceLintEditReasonTone)
	if userRow.OriginKind != connectorwire.SentOriginMain || userRow.NodeID != wireids.MachineID("node-1") ||
		userRow.Lang != proto.VoiceLintLangZh || userRow.VoiceTier != connectorwire.VoiceTierA ||
		userRow.PipelineVersion != connectorwire.SentVoicePipelineVersion || userRow.EditReason != proto.VoiceLintEditReasonTone {
		t.Fatalf("userRow metadata = %+v", userRow)
	}
	if userRow.LintHits == nil || userRow.LintHits == rep || len(userRow.LintHits.HardBlocks) != 1 {
		t.Fatalf("userRow.LintHits = %+v, want deep clone", userRow.LintHits)
	}

	// English text overrides draft report language after an owner language switch.
	enRow := connectorwire.SentAsUser{
		Connector: "lark",
		Text:      "Deploying now, will update once rollout finishes.",
		Target:    json.RawMessage(`{"chat":"f_1","identity":"user"}`),
	}
	StampSentVoiceMeta(&enRow, "user", connectorwire.SentOriginLeader, "node-2", "", rep, "")
	if enRow.Lang != proto.VoiceLintLangEn || enRow.VoiceTier != "" || enRow.PipelineVersion != connectorwire.SentVoicePipelineVersion {
		t.Fatalf("enRow = %+v", enRow)
	}

	// Bot send keeps origin_kind, node_id, lang, but strips all user voice pipeline fields.
	botRow := connectorwire.SentAsUser{
		Connector:  "larkcli",
		Text:       "Build green on main.",
		Target:     json.RawMessage(`{"chat":"oc_1","identity":"bot"}`),
		LetThrough: json.RawMessage(`{"kind":"standing_authorization","selected_sender":"larkcli:bot"}`),
	}
	StampSentVoiceMeta(&botRow, "bot", connectorwire.SentOriginInboxAgent, "node-1", connectorwire.VoiceTierB, rep, proto.VoiceLintEditReasonTone)
	if botRow.OriginKind != connectorwire.SentOriginInboxAgent || botRow.NodeID != wireids.MachineID("node-1") || botRow.Lang != proto.VoiceLintLangEn {
		t.Fatalf("botRow general provenance = %+v", botRow)
	}
	if botRow.VoiceTier != "" || botRow.PipelineVersion != "" || botRow.LintHits != nil || botRow.EditReason != "" {
		t.Fatalf("botRow leaked user voice pipeline fields: %+v", botRow)
	}
}

func TestParseNodeSentMeta(t *testing.T) {
	sid, ixID, isCard := ParseNodeSentMeta(json.RawMessage(`{"session_id":"s1","let_through":{"kind":"card","interaction_id":"ix_9"}}`))
	if sid != "s1" || ixID != "ix_9" || !isCard {
		t.Fatalf("card meta = (%q, %q, %v)", sid, ixID, isCard)
	}
	sid, ixID, isCard = ParseNodeSentMeta(json.RawMessage(`{"session_id":"s2","let_through":{"kind":"conversation_always","interaction_id":"ix_ignored"}}`))
	if sid != "s2" || ixID != "" || isCard {
		t.Fatalf("always meta = (%q, %q, %v)", sid, ixID, isCard)
	}
}

func TestChooseDefaultSenderRejectsMismatchedIdentity(t *testing.T) {
	spoofedBotKey := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityUser,
	}}
	if got := ChooseDefaultSender(spoofedBotKey, "larkcli", "bot"); got != "" {
		t.Fatalf("ChooseDefaultSender accepted mismatched identity for OptionKey=bot: %q", got)
	}
}

func TestAttestedEditReason(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name     string
		editable string
		res      *proto.Resolution
		want     proto.VoiceLintEditReason
	}{
		{"nil resolution", "draft", nil, ""},
		{"denied", "draft", &proto.Resolution{Allow: &no, EditedText: "new", EditReason: proto.VoiceLintEditReasonTone}, ""},
		{"invalid reason", "draft", &proto.Resolution{Allow: &yes, EditedText: "new", EditReason: proto.VoiceLintEditReason("bogus")}, ""},
		{"empty edited_text", "draft", &proto.Resolution{Allow: &yes, EditReason: proto.VoiceLintEditReasonTone}, ""},
		{"identical edited_text", "draft", &proto.Resolution{Allow: &yes, EditedText: "draft", EditReason: proto.VoiceLintEditReasonTone}, ""},
		{"crlf only difference", "a\r\nb", &proto.Resolution{Allow: &yes, EditedText: "a\nb", EditReason: proto.VoiceLintEditReasonTone}, ""},
		{"genuine edit", "a\r\nb", &proto.Resolution{Allow: &yes, EditedText: "a\nc", EditReason: proto.VoiceLintEditReasonTone}, proto.VoiceLintEditReasonTone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AttestedEditReason(tc.editable, tc.res); got != tc.want {
				t.Fatalf("AttestedEditReason = %q, want %q", got, tc.want)
			}
		})
	}
}
