package outboundvoice

import (
	"cmp"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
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

func TestChooseInboxDefaultSenderRejectsMismatchedIdentity(t *testing.T) {
	spoofedBotKey := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityUser,
	}}
	if got := ChooseInboxDefaultSender(spoofedBotKey, "larkcli", "", "bot"); got != "" {
		t.Fatalf("ChooseInboxDefaultSender accepted mismatched identity for OptionKey=bot: %q", got)
	}

	// P0: bot_invite must never be auto-selected as default sender across any helper.
	botInviteOnly := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot_invite", Connector: "larkcli", OptionKey: "bot_invite", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
	}}
	if got := ChooseMessageSendDefaultSender(botInviteOnly, "larkcli", "oc_team", "", "", "bot"); got != "" {
		t.Fatalf("ChooseMessageSendDefaultSender(larkcli) auto-selected bot_invite: %q", got)
	}
	disabledBotPlusInvite := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true},
		{Key: "larkcli:bot_invite", Connector: "larkcli", OptionKey: "bot_invite", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup},
	}
	if got := ChooseMessageSendDefaultSender(disabledBotPlusInvite, "lark", "oc_team", "", "", "bot"); got != "" {
		t.Fatalf("ChooseMessageSendDefaultSender(lark alias) auto-selected bot_invite: %q", got)
	}
	// When allowUserFallback=true (assistant.outbound_user_confirm=false), a unique enabled user option
	// is selected when no enabled bot is available (including numeric chat targets), while
	// enabled bots keep priority under preferredIdentity="bot", bot_invite is never selected, and
	// multiple enabled user accounts on the same channel fail closed to empty.
	numericTargetOpts := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, Disabled: true},
		{Key: "lark:acct:1:user", Connector: "lark", OptionKey: "acct:1:user", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup},
	}
	if got := ChooseMessageSendDefaultSender(numericTargetOpts, "lark", "7000000000000000096", "", "", "bot"); got != "" {
		t.Fatalf("default ChooseMessageSendDefaultSender must not fall back to user on numeric target: %q", got)
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(numericTargetOpts, "lark", "7000000000000000096", "", "", "bot", true); got != "lark:acct:1:user" {
		t.Fatalf("WithUserFallback numeric target = %q, want lark:acct:1:user", got)
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(numericTargetOpts, "lark", "7000000000000000096", "", "", "user", true); got != "lark:acct:1:user" {
		t.Fatalf("WithUserFallback user identity = %q, want lark:acct:1:user", got)
	}
	ambiguousUsers := []assistantwire.InboxOutboundOption{
		{Key: "lark:acct:1:user", Connector: "lark", OptionKey: "acct:1:user", Identity: connectorwire.OutboundIdentityUser},
		{Key: "lark:acct:2:user", Connector: "lark", OptionKey: "acct:2:user", Identity: connectorwire.OutboundIdentityUser},
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(ambiguousUsers, "lark", "7000000000000000096", "", "", "bot", true); got != "" {
		t.Fatalf("WithUserFallback ambiguous users must stay empty, got %q", got)
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(ambiguousUsers, "lark", "7000000000000000096", "", "2", "bot", true); got != "lark:acct:2:user" {
		t.Fatalf("WithUserFallback explicit sourceAccount = %q, want lark:acct:2:user", got)
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(disabledBotPlusInvite, "lark", "oc_team", "", "", "bot", true); got != "" {
		t.Fatalf("WithUserFallback must never select bot_invite: %q", got)
	}
	// Regression: explicit sourceAccount must never pick an unrelated account's or unrelated connector's bot,
	// and conflicting bots for the same sourceAccount must fail closed to empty rather than guessing.
	mixedAccountBots := []assistantwire.InboxOutboundOption{
		{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot},
		{Key: "other:acct:2:bot", Connector: "other", OptionKey: "acct:2:bot", Identity: connectorwire.OutboundIdentityBot},
		{Key: "lark:acct:1:bot", Connector: "lark", OptionKey: "acct:1:bot", Identity: connectorwire.OutboundIdentityBot},
		{Key: "lark:acct:2:user", Connector: "lark", OptionKey: "acct:2:user", Identity: connectorwire.OutboundIdentityUser},
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(mixedAccountBots, "lark", "7000000000000000096", "", "2", "bot", true); got != "lark:acct:2:user" {
		t.Fatalf("WithUserFallback sourceAccount=2 with unrelated bots = %q, want lark:acct:2:user", got)
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(mixedAccountBots[:3], "lark", "7000000000000000096", "", "2", "bot", true); got != "" {
		t.Fatalf("WithUserFallback sourceAccount=2 without matching connector/account sender = %q, want empty", got)
	}
	matchingAccountBotAndUser := []assistantwire.InboxOutboundOption{
		{Key: "lark:acct:1:bot", Connector: "lark", OptionKey: "acct:1:bot", Identity: connectorwire.OutboundIdentityBot},
		{Key: "lark:acct:2:bot", Connector: "lark", OptionKey: "acct:2:bot", Identity: connectorwire.OutboundIdentityBot},
		{Key: "lark:acct:2:user", Connector: "lark", OptionKey: "acct:2:user", Identity: connectorwire.OutboundIdentityUser},
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(matchingAccountBotAndUser, "lark", "7000000000000000096", "", "2", "bot", true); got != "lark:acct:2:bot" {
		t.Fatalf("WithUserFallback sourceAccount=2 with matching bot = %q, want lark:acct:2:bot", got)
	}
	conflictingAccountBots := []assistantwire.InboxOutboundOption{
		{Key: "lark:acct:2:bot:a", Connector: "lark", OptionKey: "acct:2:bot:a", Identity: connectorwire.OutboundIdentityBot},
		{Key: "lark:acct:2:bot:b", Connector: "lark", OptionKey: "acct:2:bot:b", Identity: connectorwire.OutboundIdentityBot},
		{Key: "lark:acct:2:user", Connector: "lark", OptionKey: "acct:2:user", Identity: connectorwire.OutboundIdentityUser},
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(conflictingAccountBots, "lark", "7000000000000000096", "", "2", "bot", true); got != "" {
		t.Fatalf("WithUserFallback conflicting bots on sourceAccount=2 = %q, want empty (fail closed)", got)
	}
	crossConnectorUserOnly := []assistantwire.InboxOutboundOption{
		{Key: "other:acct:2:user", Connector: "other", OptionKey: "acct:2:user", Identity: connectorwire.OutboundIdentityUser},
	}
	if got := ChooseMessageSendDefaultSenderWithUserFallback(crossConnectorUserOnly, "lark", "7000000000000000096", "", "2", "bot", true); got != "" {
		t.Fatalf("WithUserFallback cross-connector user on explicit sourceAccount=2 = %q, want empty", got)
	}
	if got := ChooseInboxDefaultSender(botInviteOnly, "larkcli", "", "bot"); got != "" {
		t.Fatalf("ChooseInboxDefaultSender(larkcli) auto-selected bot_invite: %q", got)
	}
	if got := ChooseInboxDefaultSender(botInviteOnly, "extim", "", "bot"); got != "" {
		t.Fatalf("ChooseInboxDefaultSender(other) auto-selected bot_invite: %q", got)
	}
	if !IsBotSenderKey("larkcli:bot_invite") || !IsBotSenderKey("bot_invite") {
		t.Fatal("IsBotSenderKey must recognize bot_invite sender keys for im_bot telemetry isolation")
	}
	for _, kind := range []string{"card", "user_direct"} {
		if !AllowsBotInviteDispatch(kind) {
			t.Fatalf("AllowsBotInviteDispatch(%q) = false, want true", kind)
		}
	}
	for _, kind := range []string{"", "autonomous", "standing_authorization", "agent_communication", "composite_one_shot"} {
		if AllowsBotInviteDispatch(kind) {
			t.Fatalf("AllowsBotInviteDispatch(%q) = true, want false", kind)
		}
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	since, until := now.Add(-time.Hour), now.Add(time.Hour)
	plainBotRow := connectorwire.SentAsUser{
		At:         now,
		Connector:  "larkcli",
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_team_1","identity":"bot"}`),
		LetThrough: json.RawMessage(`{"kind":"card","scenario":"assistant_message","outcome":"sent","selected_sender":"larkcli:bot"}`),
	}
	if chat, scenario, ok := SelfCheckBotRuleCandidate(plainBotRow, since, until); !ok || chat != "oc_team_1" || scenario != "assistant_message" {
		t.Fatalf("SelfCheckBotRuleCandidate(plain bot) = (%q, %q, %v)", chat, scenario, ok)
	}
	botInviteRow := plainBotRow
	botInviteRow.LetThrough = json.RawMessage(`{"kind":"card","scenario":"assistant_message","outcome":"sent","selected_sender":"larkcli:bot_invite"}`)
	if _, _, ok := SelfCheckBotRuleCandidate(botInviteRow, since, until); ok {
		t.Fatal("SelfCheckBotRuleCandidate must exclude bot_invite sends from standing rule recommendations")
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

func TestStampSentVoiceMetaAttachesAnonymousObservationsDecoupledFromGate(t *testing.T) {
	// Gate off (lintHits == nil) + bare/redundant entity IDs -> records anonymous Observations.
	obsRow := connectorwire.SentAsUser{
		Connector:  "larkcli",
		Text:       "见 https://ops.example.com/deploy/15528421，单号 15528421，任务 305132802", // i18n-ignore: Chinese test fixture
		Target:     json.RawMessage(`{"chat":"ch_1","identity":"user"}`),
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"larkcli:user"}`),
	}
	StampSentVoiceMeta(&obsRow, "user", connectorwire.SentOriginMain, "node-1", "", nil, "")
	if obsRow.LintHits == nil || obsRow.LintHits.Lang != proto.VoiceLintLangZh ||
		len(obsRow.LintHits.HardBlocks) != 0 || len(obsRow.LintHits.SoftHints) != 0 ||
		len(obsRow.LintHits.Observations) != 2 ||
		obsRow.LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID ||
		obsRow.LintHits.Observations[0].Count != 1 ||
		obsRow.LintHits.Observations[1].Code != proto.VoiceLintObservationCodeREDUNDANTURLID ||
		obsRow.LintHits.Observations[1].Count != 1 {
		t.Fatalf("off-mode user send observations = %+v", obsRow.LintHits)
	}

	// Gate off + clean text -> LintHits stays nil (SQL NULL).
	cleanRow := connectorwire.SentAsUser{
		Connector: "larkcli",
		Text:      "收到，我先看下", // i18n-ignore: Chinese test fixture
		Target:    json.RawMessage(`{"chat":"ch_1","identity":"user"}`),
	}
	StampSentVoiceMeta(&cleanRow, "user", connectorwire.SentOriginMain, "node-1", "", nil, "")
	if cleanRow.LintHits != nil {
		t.Fatalf("clean user send must keep LintHits nil, got %+v", cleanRow.LintHits)
	}

	// Bot send with bare entity IDs still keeps LintHits nil (im_bot isolation).
	botRow := connectorwire.SentAsUser{
		Connector:  "larkcli",
		Text:       "任务 305132802 已完成", // i18n-ignore: Chinese test fixture
		Target:     json.RawMessage(`{"chat":"ch_1","identity":"bot"}`),
		LetThrough: json.RawMessage(`{"kind":"card","selected_sender":"larkcli:bot"}`),
	}
	StampSentVoiceMeta(&botRow, "bot", connectorwire.SentOriginMain, "node-1", "", nil, "")
	if botRow.LintHits != nil {
		t.Fatalf("bot send must keep LintHits nil, got %+v", botRow.LintHits)
	}

	// CloneLintReport preserves Observations via deep copy.
	cloned := CloneLintReport(obsRow.LintHits)
	if cloned == nil || cloned == obsRow.LintHits || len(cloned.Observations) != 2 {
		t.Fatalf("CloneLintReport = %+v", cloned)
	}
	cloned.Observations[0].Count = 99
	if obsRow.LintHits.Observations[0].Count != 1 {
		t.Fatalf("CloneLintReport aliased Observations slice")
	}

	// Owner hand-typed direct send (Inbox reply box / composer) must never carry model entity observations.
	ownerRow := connectorwire.SentAsUser{
		Connector:  "larkcli",
		Text:       "任务 305132802 我直接跟进", // i18n-ignore: Chinese owner-typed fixture
		Target:     json.RawMessage(`{"chat":"ch_1","identity":"user"}`),
		LetThrough: json.RawMessage(`{"kind":"user_direct","surface":"inbox_reply"}`),
	}
	StampSentVoiceMeta(&ownerRow, "user", connectorwire.SentOriginDesktop, "node-1", "", nil, "")
	if ownerRow.LintHits != nil {
		t.Fatalf("owner hand-typed send must keep LintHits nil, got %+v", ownerRow.LintHits)
	}

	// Even when StampSentVoiceMeta runs before StampSentAuthorship without LetThrough surface,
	// StampSentAuthorship strips Observations and returns observation-only LintHits to nil.
	deferredOwnerRow := connectorwire.SentAsUser{
		Connector: "larkcli",
		Text:      "任务 305132802 我自己手打发出去", // i18n-ignore: Chinese owner-typed fixture
		Target:    json.RawMessage(`{"chat":"ch_1","identity":"user"}`),
	}
	StampSentVoiceMeta(&deferredOwnerRow, "user", connectorwire.SentOriginDesktop, "node-1", "", nil, "")
	if deferredOwnerRow.LintHits == nil || len(deferredOwnerRow.LintHits.Observations) != 1 {
		t.Fatalf("pre-authorship stamp expected observations before owner check, got %+v", deferredOwnerRow.LintHits)
	}
	StampSentAuthorship(&deferredOwnerRow, "user", "user_direct", SurfaceInboxReply, deferredOwnerRow.Text, proto.ToneCardRef{})
	if deferredOwnerRow.Authored != proto.SentAuthoredOwner || deferredOwnerRow.LintHits != nil {
		t.Fatalf("StampSentAuthorship must strip observations for owner-authored sends: authored=%q lint_hits=%+v",
			deferredOwnerRow.Authored, deferredOwnerRow.LintHits)
	}

	// GitHub connector autolinks # and owner/repo# refs but still observes GitLab !258 refs.
	ghRow := connectorwire.SentAsUser{
		Connector: "github",
		Text:      "See org/repo#120853343 and #120853344, plus !258.",
		Target:    json.RawMessage(`{"ref":"org/repo#1","identity":"user"}`),
	}
	StampSentVoiceMeta(&ghRow, "user", connectorwire.SentOriginAPI, "node-1", "", nil, "")
	if ghRow.LintHits == nil || len(ghRow.LintHits.Observations) != 1 ||
		ghRow.LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBAREMRREF ||
		ghRow.LintHits.Observations[0].Count != 1 {
		t.Fatalf("github connector observations = %+v, want only BARE_MR_REF:1", ghRow.LintHits)
	}
}

func TestMergeAndMetaObservations(t *testing.T) {
	// AttachObservationsWithMeta honors connector-supplied HandlePrefixes and Autolinks without mutating caller slices.
	prefixes := []string{"ch_", "usr_"}
	autolinks := []string{"!"}
	got := AttachObservationsWithMeta(nil, "Check ch_9f8e7d6c and !258 for task 305132802.", "examplechat", prefixes, autolinks)
	if got == nil || len(got.Observations) != 2 {
		t.Fatalf("AttachObservationsWithMeta = %+v, want 2 observations (OPAQUE_HANDLE + BARE_LABELED_ENTITY_ID, !258 exempted)", got)
	}
	if got.Observations[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID ||
		got.Observations[1].Code != proto.VoiceLintObservationCodeRAWINTERNALHANDLE {
		t.Fatalf("unexpected observation codes: %+v", got.Observations)
	}

	// Clean text preserves nil.
	if clean := AttachObservationsWithMeta(nil, "All clear!", "examplechat", prefixes, autolinks); clean != nil {
		t.Fatalf("clean text must keep LintHits nil, got %+v", clean)
	}

	// MergeObservations is idempotent and does not mutate input report.
	base := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangEn,
		Observations: []proto.VoiceLintObservation{
			{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 1},
		},
	}
	merged := MergeObservations(base, proto.VoiceLintLangEn, []proto.VoiceLintObservation{
		{Code: proto.VoiceLintObservationCodeBAREMRREF, Count: 1},
		{Code: proto.VoiceLintObservationCodeRAWINTERNALHANDLE, Count: 2},
	})
	if len(base.Observations) != 1 {
		t.Fatalf("MergeObservations mutated input base report: %+v", base.Observations)
	}
	if merged == nil || len(merged.Observations) != 2 ||
		merged.Observations[0].Code != proto.VoiceLintObservationCodeBAREMRREF || merged.Observations[0].Count != 1 ||
		merged.Observations[1].Code != proto.VoiceLintObservationCodeRAWINTERNALHANDLE || merged.Observations[1].Count != 2 {
		t.Fatalf("MergeObservations = %+v", merged)
	}
}

func TestChooseMessageSendDefaultSenderWithUserFallbackPropertyInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		channel := rapid.SampledFrom([]string{"lark", "larkcli", "other"}).Draw(t, "channel")
		target := rapid.SampledFrom([]string{"oc_team", "7000000000000000096", "ou_alice"}).Draw(t, "target")
		replyTo := rapid.SampledFrom([]string{"", "om_reply_1", "7499991"}).Draw(t, "replyTo")
		sourceAccount := rapid.SampledFrom([]string{"", "1", "2", "work"}).Draw(t, "sourceAccount")
		preferredIdentity := rapid.SampledFrom([]string{"", "bot", "user", "unknown"}).Draw(t, "preferredIdentity")
		allowUserFallback := rapid.Bool().Draw(t, "allowUserFallback")

		optCount := rapid.IntRange(0, 6).Draw(t, "optCount")
		options := make([]assistantwire.InboxOutboundOption, optCount)
		for i := range options {
			conn := rapid.SampledFrom([]string{"lark", "larkcli", "other"}).Draw(t, "conn")
			optKey := rapid.SampledFrom([]string{
				"bot", "user", "bot_invite",
				"acct:1:bot", "acct:2:bot", "acct:work:bot",
				"acct:1:user", "acct:2:user", "acct:work:user",
				"acct:2:bot:a", "acct:2:bot:b",
			}).Draw(t, "optKey")
			id := rapid.SampledFrom([]connectorwire.OutboundIdentity{
				"", connectorwire.OutboundIdentityBot, connectorwire.OutboundIdentityUser, connectorwire.OutboundIdentity("delegate"),
			}).Draw(t, "id")
			dispatchTarget := rapid.SampledFrom([]string{"", target, "oc_other"}).Draw(t, "dispatchTarget")
			disabled := rapid.Bool().Draw(t, "disabled")
			options[i] = assistantwire.InboxOutboundOption{
				Key:            proto.SenderKey(conn + ":" + optKey),
				Connector:      conn,
				OptionKey:      optKey,
				Identity:       id,
				DispatchTarget: dispatchTarget,
				Disabled:       disabled,
			}
		}

		got := ChooseMessageSendDefaultSenderWithUserFallback(options, channel, target, replyTo, sourceAccount, preferredIdentity, allowUserFallback)
		if got == "" {
			return
		}
		if proto.IsBotInviteSenderKey(got) {
			t.Fatalf("selected bot_invite sender %q", got)
		}
		var matches []assistantwire.InboxOutboundOption
		for _, opt := range options {
			if opt.Key == got {
				matches = append(matches, opt)
			}
		}
		if len(matches) == 0 {
			t.Fatalf("selected sender %q absent from options", got)
		}
		hasValidMatch := false
		for _, chosen := range matches {
			if IsBotInviteOption(chosen) {
				continue
			}
			if chosen.DispatchTarget != "" && chosen.DispatchTarget != target {
				continue
			}
			if replyTo != "" && !OptionSupportsNativeReply(chosen, channel, target, replyTo) {
				continue
			}
			if sourceAccount != "" {
				if !allowUserFallback || chosen.Disabled || !OptionMatchesSourceAccount(chosen.OptionKey, sourceAccount) || (channel != "" && chosen.Connector != channel) {
					continue
				}
			}
			if !allowUserFallback && preferredIdentity != "user" && chosen.Identity == connectorwire.OutboundIdentityUser {
				continue
			}
			hasValidMatch = true
			break
		}
		if !hasValidMatch {
			t.Fatalf("selected sender %q violates selection invariants (channel=%q target=%q replyTo=%q sourceAccount=%q pref=%q allowUser=%v matches=%+v)",
				got, channel, target, replyTo, sourceAccount, preferredIdentity, allowUserFallback, matches)
		}
	})
}

// Renaming a source must not change its choices. An owner identity is
// selectable only on the requested source, never on a peer with a matching key.
func TestPreparedSenderIndependentOfSourceName(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.StringMatching(`[a-z][a-z0-9]{1,15}`).Draw(t, "source")
		disabled := rapid.Bool().Draw(t, "disabled")
		for _, source := range []string{"larkcli", id} {
			option := func(key, identity string) assistantwire.InboxOutboundOption {
				return assistantwire.InboxOutboundOption{Key: proto.SenderKey(source + ":" + key), Connector: source, OptionKey: key, Identity: connectorwire.OutboundIdentity(identity), DispatchTarget: "room", ResolvedTarget: "room", ChatScope: connectorwire.OutboundChatScopeGroup}
			}
			bot, user, invite := option("bot", "bot"), option("user", "user"), option("bot_invite", "bot")
			bot.Disabled = disabled
			options := []assistantwire.InboxOutboundOption{user, invite, bot}
			for _, want := range []assistantwire.InboxOutboundOption{bot, user} {
				pref := string(want.Identity)
				if got := ChooseInboxDefaultSender(options, source, "", pref); got != want.Key {
					t.Fatalf("inbox default = %q, want %q", got, want.Key)
				}
				if got := ChooseMessageSendDefaultSender(options, source, "room", "", "", pref); got != want.Key {
					t.Fatalf("message default = %q, want %q", got, want.Key)
				}
			}
			if got := ChooseInboxDefaultSender([]assistantwire.InboxOutboundOption{option("acct:mine:user", "user")}, source, "other", "bot"); got != "" {
				t.Fatalf("wrong account selected %q", got)
			}
			if got := ChooseInboxDefaultSender(options[:2], source, "", "bot"); got != "" {
				t.Fatalf("promoted invite or user to %q", got)
			}
			if got := ChooseInboxDefaultSender([]assistantwire.InboxOutboundOption{invite}, source, "", "bot_invite"); got != "" {
				t.Fatalf("selected invite %q", got)
			}
			if got := ChooseInboxDefaultSender(options, source+"-peer", "", "user"); got != "" {
				t.Fatalf("cross-source identity %q", got)
			}
		}
	})
}

func TestUnavailableSourceCannotSwitchDefaultBot(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		source := rapid.StringMatching(`[a-z][a-z0-9]{1,15}`).Draw(t, "source")
		other := assistantwire.InboxOutboundOption{Key: "peer:app", Connector: "peer", OptionKey: "app", Identity: connectorwire.OutboundIdentityBot}
		if source == other.Connector {
			source = "local"
		}
		for _, id := range []string{"larkcli", source} {
			failed := assistantwire.InboxOutboundOption{Key: proto.SenderKey(id + ":unavailable"), Connector: id, OptionKey: "unavailable", Disabled: true}
			disabled := assistantwire.InboxOutboundOption{Key: proto.SenderKey(id + ":bot"), Connector: id, OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, Disabled: true, ChatScope: connectorwire.OutboundChatScopeOwnerDM, ResolvedTarget: "oc_dm"}
			for _, opt := range []assistantwire.InboxOutboundOption{failed, disabled} {
				options := []assistantwire.InboxOutboundOption{other, opt}
				if rapid.Bool().Draw(t, "reverse") {
					options[0], options[1] = options[1], options[0]
				}
				if got := ChooseMessageSendDefaultSender(options, id, "oc_dm", "", "", "bot"); got != "" && got != opt.Key {
					t.Fatalf("unavailable source switched to %q", got)
				}
				if got := ChooseMessageSendDefaultSender(options, id, "oc_dm", "om_reply", "", "bot"); got != "" {
					t.Fatalf("unavailable reply picked %q", got)
				}
				if got := ChooseInboxDefaultSender(options, id, "", "bot"); got != "" && got != opt.Key {
					t.Fatalf("unavailable inbox switched to %q", got)
				}
			}
			if got := ChooseMessageSendDefaultSender([]assistantwire.InboxOutboundOption{disabled}, id, "oc_dm", "", "", "bot"); got != disabled.Key {
				t.Fatalf("missing unavailable DM choice %q", got)
			}
		}
	})
}

func TestReplyUsesPreparedAddress(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		source := rapid.StringMatching(`[a-z][a-z0-9]{1,15}`).Draw(t, "source")
		target := "oc_team"
		native := assistantwire.InboxOutboundOption{Connector: source, OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, Key: proto.SenderKey(source + ":bot"), ResolvedTarget: target, DispatchTarget: target}
		peer := assistantwire.InboxOutboundOption{Connector: "peer", Key: "peer:acct:1:user", OptionKey: "acct:1:user", Identity: connectorwire.OutboundIdentityUser, DispatchTarget: target, ResolvedTarget: "700123456"}
		if OptionSupportsNativeReply(native, source, target, "700999") || !OptionSupportsNativeReply(peer, source, target, "700999") {
			t.Fatal("reply validation ignored the prepared conversation")
		}
		if _, err := FilterAndCheckMessageSendOptions(nil, source, target, "700999", false, i18n.En, false, nil, []assistantwire.InboxOutboundOption{native, peer}); err != nil {
			t.Fatal(err)
		}
		if got := ChooseMessageSendDefaultSender([]assistantwire.InboxOutboundOption{native, peer}, source, target, "700999", "", "bot"); got != "" {
			t.Fatalf("silently promoted %q", got)
		}
	})
}

func TestBotDefaultScopesAccountsBeforeChoosing(t *testing.T) {
	bot := func(source, key string) assistantwire.InboxOutboundOption {
		return assistantwire.InboxOutboundOption{Connector: source, OptionKey: key, Key: proto.SenderKey(source + ":" + key), Identity: connectorwire.OutboundIdentityBot}
	}
	local, peer := bot("larkcli", "acct:1:bot"), bot("alpha", "bot")
	first, second := bot("lark", "acct:1:bot"), bot("lark", "acct:2:bot")
	user := assistantwire.InboxOutboundOption{Connector: "larkcli", OptionKey: "user", Key: "larkcli:user", Identity: connectorwire.OutboundIdentityUser}
	off := user
	off.Disabled = true
	offlineBot := bot("larkcli", "bot")
	offlineBot.Disabled, offlineBot.ResolvedTarget = true, "oc_team"
	for _, tc := range []struct {
		name, target string
		options      []assistantwire.InboxOutboundOption
		want         proto.SenderKey
	}{
		{"unresolved", "ou_alice", []assistantwire.InboxOutboundOption{peer, local}, local.Key},
		{"chat_with_disabled_sibling", "oc_team", []assistantwire.InboxOutboundOption{peer, local, off}, local.Key},
		{"local_before_family", "ou_alice", []assistantwire.InboxOutboundOption{first, local}, local.Key},
		{"ambiguous_family", "ou_alice", []assistantwire.InboxOutboundOption{first, second, user}, ""},
		{"ambiguous_local", "ou_alice", []assistantwire.InboxOutboundOption{local, bot("larkcli", "acct:2:bot")}, ""},
		{"ambiguous_local_with_disabled_sibling", "oc_team", []assistantwire.InboxOutboundOption{local, bot("larkcli", "acct:2:bot"), off}, ""},
		{"ambiguous_family_with_disabled_sibling", "oc_team", []assistantwire.InboxOutboundOption{first, second, off}, ""},
		{"mixed_family", "ou_alice", []assistantwire.InboxOutboundOption{first, peer}, ""},
		{"mixed_family_chat", "oc_team", []assistantwire.InboxOutboundOption{first, peer}, ""},
		{"configured_bot_before_accounts", "ou_alice", []assistantwire.InboxOutboundOption{local, bot("larkcli", "bot")}, "larkcli:bot"},
		{"unavailable_preference_with_several_bots", "oc_team", []assistantwire.InboxOutboundOption{local, bot("larkcli", "acct:2:bot"), offlineBot}, ""},
		{"unavailable_preference_with_mapped_accounts", "ou_alice", []assistantwire.InboxOutboundOption{first, second, offlineBot}, ""},
		{"no_personal_substitution", "ou_alice", []assistantwire.InboxOutboundOption{peer, user}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				got := ChooseMessageSendDefaultSenderWithUserFallback(tc.options, "larkcli", tc.target, "", "", "bot", true)
				if got != tc.want {
					t.Errorf("first option %q: got %q, want %q", tc.options[0].Key, got, tc.want)
				}
				slices.Reverse(tc.options)
			}
		})
	}
	for _, options := range [][]assistantwire.InboxOutboundOption{{local, bot("larkcli", "acct:2:bot")}, {first, second}} {
		for range 2 {
			got := ChooseMessageSendDefaultSenderWithUserFallback(options, "larkcli", "oc_team", "", "", "bot", true)
			if got != options[0].Key {
				t.Errorf("unrestricted chat: got %q, want first prepared bot %q", got, options[0].Key)
			}
			slices.Reverse(options)
		}
	}
}

func TestDisabledSiblingKeepsPreparedBotDefault(t *testing.T) {
	for _, tc := range []struct{ source, bot, want string }{
		{"local", "local", "local:acct:2:bot"},
		{"larkcli", "lark", "lark:acct:2:bot"},
		{"local", "peer", ""},
	} {
		options := []assistantwire.InboxOutboundOption{
			{Connector: tc.source, Key: proto.SenderKey(tc.source + ":user"), OptionKey: "user", Identity: connectorwire.OutboundIdentityUser, Disabled: true},
			{Connector: tc.bot, Key: proto.SenderKey(tc.bot + ":acct:2:bot"), OptionKey: "acct:2:bot", Identity: connectorwire.OutboundIdentityBot},
		}
		for _, fallback := range []bool{false, true} {
			for range 2 {
				got := ChooseMessageSendDefaultSenderWithUserFallback(options, tc.source, "oc_team", "", "", "bot", fallback)
				if string(got) != tc.want {
					t.Errorf("requested %s, prepared %s, fallback=%t: got %q, want %q", tc.source, tc.bot, fallback, got, tc.want)
				}
				slices.Reverse(options)
			}
		}
	}
}

// Model the pre-change priorities for account bots. Main picked the first bot in
// an unrestricted chat, otherwise the unique local bot or a sole family bot.
func TestPreparedAccountBotDefaultsAgainstMain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		channel := rapid.SampledFrom([]string{"larkcli", "lark", "alpha"}).Draw(t, "channel")
		target := rapid.SampledFrom([]string{"oc_team", "ou_alice", "a@example.com"}).Draw(t, "target")
		account := rapid.SampledFrom([]string{"", "", "1", "2"}).Draw(t, "account")
		var options []assistantwire.InboxOutboundOption
		for _, source := range []string{"alpha", "lark", "larkcli"} {
			for _, key := range []string{"acct:1:bot", "acct:2:bot"} {
				state := rapid.SampledFrom([]string{"absent", "enabled", "disabled"}).Draw(t, source+":"+key)
				if state != "absent" {
					options = append(options, assistantwire.InboxOutboundOption{
						Connector: source, OptionKey: key, Key: proto.SenderKey(source + ":" + key),
						Identity: connectorwire.OutboundIdentityBot, Disabled: state == "disabled",
					})
				}
			}
		}
		options = rapid.Permutation(options).Draw(t, "order")
		var enabled, local, family []proto.SenderKey
		var restricted bool
		for _, o := range options {
			if o.Disabled {
				restricted = restricted || o.Connector == channel
				continue
			}
			if account != "" && (o.Connector != channel || o.OptionKey != "acct:"+account+":bot") {
				continue
			}
			enabled = append(enabled, o.Key)
			if o.Connector == channel {
				local = append(local, o.Key)
			} else if o.Connector == ChannelFamily(channel) {
				family = append(family, o.Key)
			}
		}
		var previous proto.SenderKey
		switch {
		case !restricted && account == "" && ValidMessageChat(target) && len(enabled) > 0:
			previous = enabled[0]
		case len(local) == 1:
			previous = local[0]
		case !restricted && len(enabled) == 1 && len(family) == 1:
			previous = family[0]
		}
		got := ChooseMessageSendDefaultSenderWithUserFallback(options, channel, target, "", account, "bot", true)
		if slices.Contains(local, previous) && got != previous {
			t.Fatalf("lost requested bot %q, got %q", previous, got)
		}
		candidates := local
		if len(candidates) == 0 && len(family) == len(enabled) {
			candidates = family
		}
		if len(candidates) == 1 && got != candidates[0] {
			t.Fatalf("lost sole eligible bot %q, got %q", candidates[0], got)
		}
		if !restricted && account == "" && ValidMessageChat(target) && len(candidates) > 1 && got != candidates[0] {
			t.Fatalf("lost first scoped chat bot %q, got %q", candidates[0], got)
		}
		if got != "" && !slices.Contains(candidates, got) {
			t.Fatalf("selected %q outside %q", got, candidates)
		}
		if previous == "" && got != "" && len(candidates) != 1 {
			t.Fatalf("selected %q from ambiguous accounts %q", got, candidates)
		}
	})
}

// Check the other paths too, including replies, explicit accounts and personal senders.
// Use the same prepared addresses for both sides, as reply validation has its own tests.
func TestPreparedDefaultOnlyWidensForRequestedIdentity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		channel := rapid.SampledFrom([]string{"slack", "larkcli", "lark", ""}).Draw(t, "channel")
		target := rapid.SampledFrom([]string{"someone@example.com", "Alice", "ou_1", "oc_team"}).Draw(t, "target")
		preference := rapid.SampledFrom([]string{"bot", "user", ""}).Draw(t, "identity")
		reply := rapid.SampledFrom([]string{"", "om_reply", "123"}).Draw(t, "reply")
		account := rapid.SampledFrom([]string{"", "work"}).Draw(t, "account")
		fallback := rapid.Bool().Draw(t, "fallback")
		opts := make([]assistantwire.InboxOutboundOption, rapid.IntRange(1, 6).Draw(t, "count"))
		for i := range opts {
			id := rapid.SampledFrom([]string{"bot", "user"}).Draw(t, "id")
			opts[i] = assistantwire.InboxOutboundOption{
				Key:            proto.SenderKey(string(rune('a' + i))),
				Connector:      rapid.SampledFrom([]string{"larkcli", "lark", "slack"}).Draw(t, "source"),
				OptionKey:      rapid.SampledFrom([]string{id, "acct:work:" + id, "acct:home:" + id, "bot_invite"}).Draw(t, "key"),
				Identity:       connectorwire.OutboundIdentity(id),
				Disabled:       rapid.Bool().Draw(t, "disabled"),
				DispatchTarget: rapid.SampledFrom([]string{"", target, "oc_other"}).Draw(t, "dispatch"),
				ResolvedTarget: rapid.SampledFrom([]string{"", "oc_res"}).Draw(t, "resolved"),
			}
		}

		got := ChooseMessageSendDefaultSenderWithUserFallback(opts, channel, target, reply, account, preference, fallback)
		// A source name alone never makes the first account unambiguous.
		var disabledOnSource bool
		var exact, firstBot proto.SenderKey
		var bots, users []assistantwire.InboxOutboundOption
		var chosen assistantwire.InboxOutboundOption
		for _, o := range opts {
			disabledOnSource = disabledOnSource || o.Connector == channel && o.Disabled
			if o.Key == got {
				chosen = o
			}
			if IsBotInviteOption(o) || o.DispatchTarget != "" && o.DispatchTarget != target ||
				reply != "" && !OptionSupportsNativeReply(o, channel, target, reply) ||
				account != "" && (!OptionMatchesSourceAccount(o.OptionKey, account) || channel != "" && o.Connector != channel) ||
				o.Disabled && (fallback || o.Connector != channel || !ValidMessageChat(target)) {
				continue
			}
			if exact == "" && o.Connector == channel && o.OptionKey == preference && string(o.Identity) == preference {
				exact = o.Key
			}
			if preference == "bot" && o.Identity == connectorwire.OutboundIdentityBot {
				if firstBot == "" {
					firstBot = o.Key
				}
				bots = append(bots, o)
			} else if o.Identity == connectorwire.OutboundIdentityUser {
				users = append(users, o)
			}
		}
		var previous proto.SenderKey
		if account == "" {
			previous = exact
			if !fallback || ValidMessageChat(target) && !disabledOnSource {
				previous = cmp.Or(exact, firstBot)
			}
		}
		if previous == "" && fallback {
			candidates := users
			if len(bots) != 0 {
				candidates = bots
			}
			if len(candidates) > 1 {
				candidates = slices.DeleteFunc(candidates, func(o assistantwire.InboxOutboundOption) bool { return o.Connector != channel })
			}
			if len(candidates) == 1 {
				previous = candidates[0].Key
			}
		}
		for _, o := range opts {
			if o.Key == previous && !o.Disabled && got != previous &&
				(o.Connector == channel || o.Connector == ChannelFamily(channel) && (!fallback || len(bots) <= 1)) {
				t.Fatalf("lost enabled default %q for %q, got %q", previous, channel, got)
			}
		}
		if got == "" || chosen.Disabled {
			return
		}
		if chosen.Connector != channel && chosen.Connector != ChannelFamily(channel) {
			t.Fatalf("request on %q switched to %q", channel, chosen.Connector)
		}
		if got != previous && (chosen.Connector != channel || string(chosen.Identity) != preference) {
			t.Fatalf("enabled sender %q differs from main %q outside the requested source and identity", got, previous)
		}
	})
}

func TestUnresolvedBotDefaultUsesRequestedSource(t *testing.T) {
	opts := []assistantwire.InboxOutboundOption{
		{Key: "lark:bot", Connector: "lark", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, ResolvedTarget: "oc_res"},
	}
	for _, fallback := range []bool{false, true} {
		for _, target := range []string{"someone@example.com", "Alice", "ou_1"} {
			for channel, want := range map[string]proto.SenderKey{"slack": "", "larkcli": "lark:bot", "lark": "lark:bot"} {
				if got := ChooseMessageSendDefaultSenderWithUserFallback(opts, channel, target, "", "", "bot", fallback); got != want {
					t.Errorf("channel %q target %q fallback %t: got %q, want %q", channel, target, fallback, got, want)
				}
			}
		}
	}
}
