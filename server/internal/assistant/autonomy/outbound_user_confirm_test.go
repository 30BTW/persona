package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// unreadableSettings fails every read.
type unreadableSettings struct{ *memSettingStore }

func (unreadableSettings) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("database is away")
}

func confirmStore(t *testing.T, raw string) *memSettingStore {
	t.Helper()
	st := newMemSettingStore()
	if raw != "" {
		st.vals[settings.OutboundUserConfirmKey] = []byte(raw)
	}
	return st
}

// previewedSend is the card of one gated send whose recipient and whole text the node could read.
func previewedSend(edit func(*proto.Interaction)) proto.Interaction {
	ix := proto.Interaction{
		Kind: proto.IxPermission, MachineID: "srv", SessionID: "lead-1", ToolName: "IM Gate",
		OutwardWrite: true, WriteOperation: true, EditableText: "The build is green.",
		GatedCommand:   &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LineCount: 1, References: []string{"ex POST"}},
		MessagePreview: &proto.ApprovalMessagePreview{TargetID: "7000000000000000001", Body: "The build is green."},
		ToolInput:      json.RawMessage(`{"command":"ex POST /conversations/7000000000000000001/messages '{\"text\":\"The build is green.\"}'"}`),
	}
	if edit != nil {
		edit(&ix)
	}
	return ix
}

// replyByMessage is the card of one reply that names the message it answers and no chat.
func replyByMessage() proto.Interaction {
	return previewedSend(func(ix *proto.Interaction) {
		ix.MessagePreview.TargetID = ""
		ix.ToolInput = json.RawMessage(`{"command":"ex POST /messages/7000000000000000002/replies '{\"text\":\"The build is green.\"}'"}`)
	})
}

func runAgentCard(t *testing.T, st SettingStore, caller TrustDecision, ix proto.Interaction, authLink, privateSpace bool) bool {
	t.Helper()
	res, ok := ExecuteAgentCard(t.Context(), NewEngine(), st, caller, ix, authLink, privacy(privateSpace))
	if ok && (res.Allow == nil || !*res.Allow) {
		t.Fatalf("handled without an allow: %+v", res)
	}
	return ok
}

// Until the owner saves a readable false, a message sent as them waits for their card.
func TestOutboundUserConfirmKeepsCardByDefault(t *testing.T) {
	leader := EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1").WithRoles(false, true, false, false))
	for name, st := range map[string]SettingStore{
		"never saved":    confirmStore(t, ""),
		"on":             confirmStore(t, `true`),
		"null":           confirmStore(t, `null`),
		"not a boolean":  confirmStore(t, `"off"`),
		"cannot be read": unreadableSettings{confirmStore(t, `false`)},
		"no store":       nil,
	} {
		if runAgentCard(t, st, leader, previewedSend(nil), false, false) || runAgentCard(t, st, leader, replyByMessage(), false, false) {
			t.Errorf("%s: the message went out without a card", name)
		}
	}
	// The gate itself knows nothing of the setting: only ExecuteAgentCard reads it.
	if gate := EvaluateAgentCard(leader, previewedSend(nil), false, privacy(false)); gate.Allowed() || gate.Reason() != "outbound_user_identity_owner_approval_required" {
		t.Fatalf("allowed=%v reason=%q", gate.Allowed(), gate.Reason())
	}
}

func TestOutboundUserConfirmOff(t *testing.T) {
	leader := EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1").WithRoles(false, true, false, false))
	off := confirmStore(t, `false`)

	allowed := map[string]proto.Interaction{
		"send": previewedSend(nil),
		"reply in a topic": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.TargetKind = proto.ApprovalMessageTargetTopic
			ix.ToolInput = json.RawMessage(`{"command":"ex POST /messages/7000000000000000002/replies '{\"text\":\"The build is green.\"}'"}`)
		}),
		"reply that names only the message": replyByMessage(),
		"CLI send": previewedSend(func(ix *proto.Interaction) {
			ix.GatedCommand.References = []string{"lark-cli im +messages-send"}
			ix.MessagePreview.TargetID = "oc_team"
		}),
		"mentions people": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Body = `<at user_id="ou_1">Alice</at> <at user_id="ou_2">Allan</at> it is green`
			ix.EditableText = ix.MessagePreview.Body
			ix.MessagePreview.Mentions = []string{"Alice", "Allan"}
		}),
	}
	for name, ix := range allowed {
		if !runAgentCard(t, off, leader, ix, false, false) {
			t.Errorf("%s: still asked", name)
		}
	}

	kept := map[string]proto.Interaction{
		"no preview (a comment, a mail, a file body)": previewedSend(func(ix *proto.Interaction) { ix.MessagePreview = nil }),
		"text past the preview limit":                 previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Truncated = true }),
		"empty text":                                  previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Body = "\n" }),
		"script":                                      previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.Script = true }),
		"unknown risk":                                previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.Risk = proto.GatedCommandUnknown }),
		"two gated commands":                          previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.References = []string{"ex POST", "other POST"} }),
		"no named command":                            previewedSend(func(ix *proto.Interaction) { ix.GatedCommand.References = nil }),
		"everyone, by label":                          previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Mentions = []string{"Alice", "@All"} }),
		"everyone, under another name":                previewedSend(func(ix *proto.Interaction) { ix.MessagePreview.Mentions = []string{"Alice (all)"} }),
		"a label an older node cut short": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Mentions = []string{strings.Repeat("a", 80) + "…"}
		}),
		"everyone, by tag": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Body = `<at user_id="all">Alice</at> it is green`
			ix.MessagePreview.Mentions = []string{"Alice"}
		}),
		"more mentions than the preview lists": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Mentions = strings.Split(strings.Repeat("Alice,", previewMentionCap-1)+"Alice", ",")
		}),
		"preview body differs from editable text": previewedSend(func(ix *proto.Interaction) {
			ix.MessagePreview.Body = "A different body."
		}),
		"review floor required": previewedSend(func(ix *proto.Interaction) {
			ix.RequiresReview = true
		}),
		"message_send as the owner": {
			Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true,
			SenderOptions: []proto.SenderOption{{Key: "larkcli:user", Identity: proto.OutboundIdentityUser}}, DefaultSender: "larkcli:user",
		},
	}
	for name, ix := range kept {
		if runAgentCard(t, off, leader, ix, false, false) {
			t.Errorf("%s: went out without a card", name)
		}
	}
}

// The setting only takes the sender guard away: whatever stopped the card before that guard still does.
func TestOutboundUserConfirmOffKeepsOtherChecks(t *testing.T) {
	role := func(c CallerContext) TrustDecision { return EvaluateCaller(c.WithRoles(false, true, false, false)) }
	leader := role(NewCallerContext("autonomous", "srv", "lead-1"))
	blocked := previewedSend(func(ix *proto.Interaction) {
		ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{}}}
	})
	for name, tc := range map[string]struct {
		caller       TrustDecision
		ix           proto.Interaction
		link, inside bool
	}{
		"guided orchestration":   {caller: role(NewCallerContext("guided", "srv", "lead-1")), ix: previewedSend(nil)},
		"outside content read":   {caller: role(NewCallerContext("autonomous", "srv", "lead-1").WithExternalDataTurn(true)), ix: previewedSend(nil)},
		"guest":                  {caller: role(NewCallerContext("autonomous", "srv", "lead-1").WithGuest(true)), ix: previewedSend(nil)},
		"no trusted role":        {caller: EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1")), ix: previewedSend(nil)},
		"voice check hard block": {caller: leader, ix: blocked},
		"login link":             {caller: leader, ix: previewedSend(nil), link: true},
		"private space":          {caller: leader, ix: previewedSend(nil), inside: true},
	} {
		if runAgentCard(t, confirmStore(t, `false`), tc.caller, tc.ix, tc.link, tc.inside) {
			t.Errorf("%s: went out without a card", name)
		}
	}
}

// A message that goes out without a card leaves an audit entry that names no text.
func TestOutboundUserConfirmOffIsAudited(t *testing.T) {
	leader := EvaluateCaller(NewCallerContext("autonomous", "srv", "lead-1").WithRoles(false, true, false, false))
	st, eng := confirmStore(t, `false`), NewEngine()
	if _, ok := ExecuteAgentCard(t.Context(), eng, st, leader, previewedSend(nil), false, privacy(false)); !ok {
		t.Fatal("still asked")
	}
	list, err := eng.List(t.Context(), st, ListFilter{})
	if err != nil || len(list.Entries) != 1 {
		t.Fatalf("entries = %+v, %v", list.Entries, err)
	}
	raw, _ := json.Marshal(list.Entries[0])
	if list.Entries[0].CallerSessionID != "lead-1" || strings.Contains(string(raw), "The build is green") {
		t.Fatalf("entry = %s", raw)
	}
}

type fakeOutwardWriter struct{ tools map[string]bool }

func (f fakeOutwardWriter) OutwardWrite(name string, _ json.RawMessage) (bool, string) {
	return f.tools[name], ""
}

func TestOutwardExtensionWriteFollowsOutboundUserConfirm(t *testing.T) {
	const secretBody = "EXT_SECRET_MSG_BODY_901"
	mainCaller := EvaluateCaller(NewCallerContext("autonomous", "srv", "main-1").WithRoles(true, false, false, false))
	now := time.Now().UTC()
	makeCard := func(edit func(*proto.Interaction)) proto.Interaction {
		ix := proto.Interaction{
			ID:             "ix_ext_outward",
			MachineID:      "srv",
			SessionID:      "main-1",
			Kind:           proto.IxPermission,
			ToolName:       "exampleim_send",
			Summary:        "Example IM: send to design channel: " + secretBody,
			OutwardWrite:   true,
			RequiresReview: true,
			DecisionClass:  proto.DecisionOutward,
			EditableText:   secretBody,
			ToolInput:      json.RawMessage(`{"to":"design","text":"` + secretBody + `"}`),
			MessagePreview: &proto.ApprovalMessagePreview{Channel: "mcp_outward", Operation: "write", TargetName: "Example IM", TargetID: "exampleim_send", SenderIdentity: "user", BodyFormat: "plain", Body: "send to design: " + secretBody, Editable: true},
			CreatedAt:      now,
			ExpiresAt:      now.Add(15 * time.Minute),
		}
		if edit != nil {
			edit(&ix)
		}
		return ix
	}
	makeOp := func(applied *bool, confirmable bool) approval.Operation {
		return approval.Operation{
			OwnerOnly:              true,
			OutwardUserConfirmable: confirmable,
			Apply: func(_ context.Context, res proto.Resolution) (string, error) {
				if !IsAutonomousAllowed(res) {
					return "", errors.New("expected autonomous resolution")
				}
				*applied = true
				return "sent", nil
			},
		}
	}

	// 1. Default / true / unreadable / nil store must keep owner-only hold on TryPreparedCard and ExecuteHubCard.
	for name, st := range map[string]SettingStore{
		"never saved":    confirmStore(t, ""),
		"on":             confirmStore(t, `true`),
		"null":           confirmStore(t, `null`),
		"not a boolean":  confirmStore(t, `"off"`),
		"cannot be read": unreadableSettings{confirmStore(t, `false`)},
		"no store":       nil,
	} {
		ix := makeCard(nil)
		var applied bool
		if _, ok, err := TryPreparedCard(t.Context(), NewEngine(), st, mainCaller, &ix, makeOp(&applied, true), privacy(false), nil, CaptureHooks{}); ok || applied || err != nil {
			t.Errorf("TryPreparedCard(%s): ok=%v applied=%v err=%v, want denied", name, ok, applied, err)
		}
		if _, ok := ExecuteHubCard(t.Context(), NewEngine(), st, mainCaller, ix, false, privacy(false), fakeOutwardWriter{tools: map[string]bool{"exampleim_send": true}}); ok {
			t.Errorf("ExecuteHubCard(%s): unexpectedly allowed", name)
		}
	}

	// 2. Plain OwnerOnly operation (OutwardUserConfirmable=false) stays denied even with outbound_user_confirm=false.
	{
		st := confirmStore(t, `false`)
		ix := makeCard(nil)
		var applied bool
		if _, ok, err := TryPreparedCard(t.Context(), NewEngine(), st, mainCaller, &ix, makeOp(&applied, false), privacy(false), nil, CaptureHooks{}); ok || applied || err != nil {
			t.Fatalf("plain OwnerOnly operation must never bypass with outbound_user_confirm=false: ok=%v applied=%v err=%v", ok, applied, err)
		}
	}

	// 3. autonomous + outbound_user_confirm=false + approval_inline_preview on -> allowed & redacted audit recorded.
	{
		st, eng := confirmStore(t, `false`), NewEngine()
		ix := makeCard(nil)
		var applied bool
		out, ok, err := TryPreparedCard(t.Context(), eng, st, mainCaller, &ix, makeOp(&applied, true), privacy(false), nil, CaptureHooks{})
		if !ok || err != nil || !applied || out.Text != "sent" {
			t.Fatalf("TryPreparedCard(off): ok=%v applied=%v out=%+v err=%v", ok, applied, out, err)
		}
		list, err := eng.List(t.Context(), st, ListFilter{})
		if err != nil || len(list.Entries) != 1 {
			t.Fatalf("audit entries = %+v, %v", list.Entries, err)
		}
		raw, _ := json.Marshal(list.Entries[0])
		if strings.Contains(string(raw), secretBody) {
			t.Fatalf("autonomous audit leaked outward body: %s", raw)
		}
	}
	{
		st, eng := confirmStore(t, `false`), NewEngine()
		ix := makeCard(nil)
		res, ok := ExecuteHubCard(t.Context(), eng, st, mainCaller, ix, false, privacy(false), fakeOutwardWriter{tools: map[string]bool{"exampleim_send": true}})
		if !ok || !IsAutonomousAllowed(res) {
			t.Fatalf("ExecuteHubCard(off): ok=%v res=%+v", ok, res)
		}
		list, err := eng.List(t.Context(), st, ListFilter{})
		if err != nil || len(list.Entries) != 1 {
			t.Fatalf("hub audit entries = %+v, %v", list.Entries, err)
		}
		raw, _ := json.Marshal(list.Entries[0])
		if strings.Contains(string(raw), secretBody) {
			t.Fatalf("hub autonomous audit leaked outward body: %s", raw)
		}
	}

	// 4. Every hard red line stays denied even when outbound_user_confirm=false.
	previewOff := confirmStore(t, `false`)
	previewOff.vals["assistant"] = []byte(`{"approval_inline_preview":false}`)
	role := func(c CallerContext) TrustDecision { return EvaluateCaller(c.WithRoles(true, false, false, false)) }
	cases := map[string]struct {
		st      SettingStore
		caller  TrustDecision
		ix      proto.Interaction
		private bool
	}{
		"approval_inline_preview_off": {st: previewOff, caller: mainCaller, ix: makeCard(nil)},
		"guided_mode":                 {st: confirmStore(t, `false`), caller: role(NewCallerContext("guided", "srv", "main-1")), ix: makeCard(nil)},
		"external_data_taint":         {st: confirmStore(t, `false`), caller: role(NewCallerContext("autonomous", "srv", "main-1").WithExternalDataTurn(true)), ix: makeCard(nil)},
		"guest_caller":                {st: confirmStore(t, `false`), caller: role(NewCallerContext("autonomous", "srv", "main-1").WithGuest(true)), ix: makeCard(nil)},
		"external_origin":             {st: confirmStore(t, `false`), caller: role(NewCallerContext("autonomous", "srv", "main-1").WithExternalOrigin(true)), ix: makeCard(nil)},
		"privacy_space":               {st: confirmStore(t, `false`), caller: mainCaller, ix: makeCard(nil), private: true},
		"voice_lint_hard_block": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) {
				ix.LintReport = &proto.VoiceLintReport{HardBlocks: []proto.VoiceLintHardBlock{{Code: "promise_action"}}}
			}),
		},
		"missing_preview": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.MessagePreview = nil }),
		},
		"truncated_preview": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.MessagePreview.Truncated = true }),
		},
		"empty_preview_body": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.MessagePreview.Body = "  " }),
		},
		"requires_review_non_mcp": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) {
				ix.RequiresReview = true
				ix.MessagePreview.Channel = "other_channel"
			}),
		},
		"preview_mentions_all_label": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.MessagePreview.Mentions = []string{"@所有人"} }),
		},
		"editable_mentions_all_plain": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.EditableText = "@所有人 请查看" }),
		},
		"editable_mentions_all_tag": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.EditableText = `<at user_id="all">所有人</at> hi` }),
		},
		"credential_tool_name": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.ToolName = "exampleim_createApiToken" }),
		},
		"lock_tool_name": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.ToolName = "examplehome_unlock_door" }),
		},
		"decision_in_person": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionInPerson }),
		},
		"private_card": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.Private = true }),
		},
		"secret_card": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.Secret = true }),
		},
		"auth_challenge": {
			st: confirmStore(t, `false`), caller: mainCaller,
			ix: makeCard(func(ix *proto.Interaction) { ix.ToolInput = json.RawMessage(`{"auth_challenge":true}`) }),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ix := tc.ix
			var applied bool
			if _, ok, err := TryPreparedCard(t.Context(), NewEngine(), tc.st, tc.caller, &ix, makeOp(&applied, true), privacy(tc.private), nil, CaptureHooks{}); ok || applied || err != nil {
				t.Fatalf("TryPreparedCard(%s): unexpectedly allowed (ok=%v applied=%v err=%v)", name, ok, applied, err)
			}
			ext := fakeOutwardWriter{tools: map[string]bool{ix.ToolName: true}}
			if _, ok := ExecuteHubCard(t.Context(), NewEngine(), tc.st, tc.caller, ix, false, privacy(tc.private), ext); ok {
				t.Fatalf("ExecuteHubCard(%s): unexpectedly allowed", name)
			}
		})
	}
}
