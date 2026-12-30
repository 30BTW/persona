package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A message a gated command sends as the owner waits for their card until they turn assistant.outbound_user_confirm
// off, and an Agent that asks to turn it off only raises a card of its own.
func TestGatedSendAsOwnerFollowsOutboundUserConfirm(t *testing.T) {
	svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
	const text = "The build is green."
	sends := func(id string, mentions ...string) bool {
		t.Helper()
		params, err := json.Marshal(map[string]any{"interaction": proto.Interaction{
			ID: id, MachineID: "server", SessionID: "lead-sess", Kind: proto.IxPermission, ToolName: "IM Gate",
			Summary: "Send a message as you", OutwardWrite: true, WriteOperation: true, EditableText: text,
			ToolInput:      json.RawMessage(`{"command":"ex POST /conversations/7000000000000000001/messages '{\"text\":\"The build is green.\"}'"}`),
			GatedCommand:   &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LineCount: 1, References: []string{"ex POST"}},
			MessagePreview: &proto.ApprovalMessagePreview{TargetID: "7000000000000000001", Body: text, Mentions: mentions},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return autonomously(t, hub, id, func(ctx context.Context) bool {
			out, _, err := svc.NodeRequest(ctx, "server", "interaction.create", params)
			r, _ := out.(proto.Resolution)
			return err == nil && r.Allow != nil && *r.Allow && r.AnsweredBy == proto.AnsweredByAssistant
		})
	}

	if sends("ix_default") {
		t.Fatal("the default let a message out without a card")
	}
	card := toolWantsCard(t, svc, hub, assistant.ToolCall{Name: settings.ToolName, MachineID: "server", SessionID: "main-sess",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.outbound_user_confirm","value":false}`)})
	if card.DecisionClass != proto.DecisionOutward {
		t.Fatalf("decision class %q", card.DecisionClass)
	}
	if sends("ix_not_approved") {
		t.Fatal("asking for the change was enough to change it")
	}

	if err := st.PutSetting(t.Context(), settings.OutboundUserConfirmKey, false); err != nil {
		t.Fatal(err)
	}
	if !sends("ix_off", "Alice") {
		t.Fatal("still asked with the setting off")
	}
	if sends("ix_everyone", "all") {
		t.Fatal("a message to everyone went out without a card")
	}

	var audit assistantwire.AutonomousAuditList
	rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit", "full", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &audit); err != nil || audit.Total != 1 || audit.Entries[0].CallerSessionID != "lead-sess" {
		t.Fatalf("audit = %s, %v", rec.Body.String(), err)
	}
	if strings.Contains(rec.Body.String(), text) {
		t.Fatal("the audit kept the message text")
	}
}

// message_send as the owner (personal "user" identity) follows assistant.outbound_user_confirm under
// autonomous orchestration while preserving every existing hard boundary.
func TestMessageSendAsOwnerFollowsOutboundUserConfirm(t *testing.T) {
	ctx := context.Background()

	numericTargetPrepare := func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
		return assistantwire.InboxOutboundPrepareResult{
			HasCapOutboundSend: true,
			Options: []assistantwire.InboxOutboundOption{
				{
					Key:               "larkcli:bot",
					Connector:         "larkcli",
					OptionKey:         "bot",
					Label:             "Bot (lark-cli)",
					Identity:          connectorwire.OutboundIdentityBot,
					ChatScope:         connectorwire.OutboundChatScopeGroup,
					Disabled:          true,
					UnavailableReason: "Bot cannot send to numeric feed target.",
				},
				{
					Key:            "lark:acct:1:user",
					Connector:      "lark",
					OptionKey:      "acct:1:user",
					Label:          "Me (Lark)",
					Identity:       connectorwire.OutboundIdentityUser,
					ChatScope:      connectorwire.OutboundChatScopeGroup,
					ResolvedTarget: "7000000000000000096",
					ResolvedName:   "Release Room",
				},
			},
		}, nil
	}

	t.Run("default_true_keeps_card_on_numeric_target", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
		hub.mu.Lock()
		hub.inboxPrepare = numericTargetPrepare
		hub.mu.Unlock()

		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(callCtx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"lark","target":"7000000000000000096","text":"Status check.","idempotency_key":"ouc-def-1"}`),
			})
		}()
		card := waitForCard(t, hub)
		if card.DefaultSender != "" {
			t.Fatalf("default DefaultSender = %q, want empty", card.DefaultSender)
		}
		if len(hub.sentOutboundList()) != 0 {
			t.Fatalf("sent before owner approval: %+v", hub.sentOutboundList())
		}
		cancel()
		<-done
	})

	t.Run("off_allows_unique_user_fallback_when_identity_bot_and_bot_disabled_on_numeric_target", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
		if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.inboxPrepare = numericTargetPrepare
		hub.mu.Unlock()

		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "message_send",
			MachineID: "server",
			SessionID: "main-sess",
			Arguments: json.RawMessage(`{"channel":"lark","target":"7000000000000000096","text":"Deploy complete SECRET_USER_MSG_01.","idempotency_key":"ouc-off-num-1"}`),
		})
		if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
			t.Fatalf("expected cardless autonomous user send, got %+v", res)
		}
		if hub.cardCount() != 0 {
			t.Fatalf("cardCount = %d, want 0", hub.cardCount())
		}
		sends := hub.sentOutboundList()
		if len(sends) != 1 || sends[0].Connector != "lark" || sends[0].OptionKey != "acct:1:user" {
			t.Fatalf("unexpected sends: %+v", sends)
		}
		list, raw := autonomousAuditList(t, svc)
		if list.Total != 1 || list.Entries[0].ActionKind != assistantwire.AutonomousActionOutboundMessage {
			t.Fatalf("expected 1 outbound_message audit entry, got %+v", list)
		}
		if strings.Contains(raw, "SECRET_USER_MSG_01") {
			t.Fatalf("audit leaked message text: %s", raw)
		}
		st.casMu.Lock()
		sentAudit := append([]db.SentAsUser(nil), st.sentAudit...)
		st.casMu.Unlock()
		if len(sentAudit) != 1 || sentAudit[0].Connector != "lark" {
			t.Fatalf("expected 1 sent_as_user row for lark, got %+v", sentAudit)
		}
		var through map[string]any
		if err := json.Unmarshal(sentAudit[0].LetThrough, &through); err != nil || through["kind"] != "autonomous" || through["outcome"] != "sent" {
			t.Fatalf("sent_as_user let_through = %s, err=%v", sentAudit[0].LetThrough, err)
		}
		var target map[string]any
		if err := json.Unmarshal(sentAudit[0].Target, &target); err != nil || target["identity"] != "user" || target["connector"] != "lark" {
			t.Fatalf("sent_as_user target = %s, err=%v", sentAudit[0].Target, err)
		}
	})

	t.Run("off_allows_configured_user_identity", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
		if err := st.PutSetting(ctx, "assistant.outbound_identity", "user"); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.inboxPrepare = func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{
					{Key: "larkcli:user", Connector: "larkcli", OptionKey: "user", Label: "Me", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Eng"},
					{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Label: "Bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Eng"},
				},
			}, nil
		}
		hub.mu.Unlock()

		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "message_send",
			MachineID: "server",
			SessionID: "main-sess",
			Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_eng_user","text":"Shipping now.","idempotency_key":"ouc-off-user-1"}`),
		})
		if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
			t.Fatalf("expected cardless user-identity send, got %+v", res)
		}
		if hub.cardCount() != 0 {
			t.Fatalf("cardCount = %d, want 0", hub.cardCount())
		}
		sends := hub.sentOutboundList()
		if len(sends) != 1 || sends[0].Connector != "larkcli" || sends[0].OptionKey != "user" {
			t.Fatalf("unexpected sends: %+v", sends)
		}
	})

	t.Run("off_still_asks_on_hard_boundaries", func(t *testing.T) {
		assertAsks := func(t *testing.T, name string, setup func(*assistant.Service, *autonomyTestHub, *autonomyMemStore), sessionID, args string) {
			t.Helper()
			t.Run(name, func(t *testing.T) {
				svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
				if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
					t.Fatal(err)
				}
				hub.mu.Lock()
				hub.inboxPrepare = numericTargetPrepare
				hub.mu.Unlock()
				if setup != nil {
					setup(svc, hub, st)
				}
				callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				done := make(chan proto.ToolResult, 1)
				go func() {
					done <- svc.Tool(callCtx, assistant.ToolCall{
						Name:      "message_send",
						MachineID: "server",
						SessionID: sessionID,
						Arguments: json.RawMessage(args),
					})
				}()
				card := waitForCard(t, hub)
				if card.ToolName != "message_send" {
					t.Fatalf("card.ToolName = %q, want message_send", card.ToolName)
				}
				if len(hub.sentOutboundList()) != 0 {
					t.Fatalf("%s sent without owner approval", name)
				}
				cancel()
				<-done
			})
		}

		// 1. @all / everyone mention
		assertAsks(t, "mentions_everyone", nil, "main-sess",
			`{"channel":"lark","target":"7000000000000000096","text":"<at user_id=\"all\">所有人</at> please read","idempotency_key":"ouc-blk-all"}`)

		// 2. Ambiguous multiple enabled user accounts on same channel
		assertAsks(t, "ambiguous_user_senders", func(_ *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			hub.mu.Lock()
			hub.inboxPrepare = func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
				return assistantwire.InboxOutboundPrepareResult{
					HasCapOutboundSend: true,
					Options: []assistantwire.InboxOutboundOption{
						{Key: "lark:acct:1:user", Connector: "lark", OptionKey: "acct:1:user", Label: "Me (Work)", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Release Room"},
						{Key: "lark:acct:2:user", Connector: "lark", OptionKey: "acct:2:user", Label: "Me (Personal)", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Release Room"},
					},
				}, nil
			}
			hub.mu.Unlock()
		}, "main-sess", `{"channel":"lark","target":"7000000000000000096","text":"Hello.","idempotency_key":"ouc-blk-ambig"}`)

		// 3. Privacy screening triggered (PII)
		assertAsks(t, "privacy_review_pii", func(_ *assistant.Service, _ *autonomyTestHub, st *autonomyMemStore) {
			if err := st.PutSetting(ctx, "assistant.outbound_privacy", "rules_only"); err != nil {
				t.Fatal(err)
			}
		}, "main-sess", `{"channel":"lark","target":"7000000000000000096","text":"My national ID number is 11010519491231002X.","idempotency_key":"ouc-blk-pii"}`)

		// 4. External-data-tainted turn
		assertAsks(t, "external_data_tainted", func(svc *assistant.Service, _ *autonomyTestHub, _ *autonomyMemStore) {
			if _, err := svc.SendParams(ctx, assistant.SendParams{
				MachineID: "server", SessionID: "main-sess", Human: true,
				Params: map[string]any{"text": "shared untrusted content", "via": "share"},
			}); err != nil {
				t.Fatal(err)
			}
		}, "main-sess", `{"channel":"lark","target":"7000000000000000096","text":"Forwarding update.","idempotency_key":"ouc-blk-taint"}`)

		// 5. Guided orchestration
		assertAsks(t, "guided_orchestration", func(svc *assistant.Service, _ *autonomyTestHub, _ *autonomyMemStore) {
			rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", `{"orchestration_policy":"guided"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT guided = %d %s", rec.Code, rec.Body.String())
			}
		}, "main-sess", `{"channel":"lark","target":"7000000000000000096","text":"Guided check.","idempotency_key":"ouc-blk-guided"}`)

		// 6. approval_inline_preview=false
		assertAsks(t, "approval_inline_preview_off", func(svc *assistant.Service, _ *autonomyTestHub, _ *autonomyMemStore) {
			rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", `{"approval_inline_preview":false}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT approval_inline_preview=false = %d %s", rec.Code, rec.Body.String())
			}
		}, "main-sess", `{"channel":"lark","target":"7000000000000000096","text":"Preview off check.","idempotency_key":"ouc-blk-preview"}`)

		// 7. bot_invite only (no enabled user or plain bot)
		assertAsks(t, "bot_invite_only", func(_ *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			hub.mu.Lock()
			hub.inboxPrepare = func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
				return assistantwire.InboxOutboundPrepareResult{
					HasCapOutboundSend: true,
					Options: []assistantwire.InboxOutboundOption{
						{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true},
						{Key: "larkcli:bot_invite", Connector: "larkcli", OptionKey: "bot_invite", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup},
					},
				}, nil
			}
			hub.mu.Unlock()
		}, "main-sess", `{"channel":"larkcli","target":"oc_invite_only","text":"Invite check.","idempotency_key":"ouc-blk-invite"}`)

		// 8. Explicit source_account must never fall back to an unrelated account or connector's enabled bot.
		assertAsks(t, "explicit_source_account_never_selects_unrelated_bot", func(_ *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			hub.mu.Lock()
			hub.inboxPrepare = func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
				return assistantwire.InboxOutboundPrepareResult{
					HasCapOutboundSend: true,
					Options: []assistantwire.InboxOutboundOption{
						{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Label: "Bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Release Room"},
						{Key: "lark:acct:1:bot", Connector: "lark", OptionKey: "acct:1:bot", Label: "Bot 1", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Release Room"},
					},
				}, nil
			}
			hub.mu.Unlock()
		}, "main-sess", `{"channel":"lark","target":"7000000000000000096","source_account":"2","text":"Account scoped.","idempotency_key":"ouc-blk-acct-bot"}`)
	})
}

// Extension outward writes (audience: human_external) follow assistant.outbound_user_confirm under
// autonomous orchestration on both AskPreparedCard and legacy AskCard while keeping every hard boundary.
func TestOutwardExtensionWriteFollowsOutboundUserConfirmE2E(t *testing.T) {
	ctx := context.Background()
	const secretBody = "EXT_E2E_SECRET_BODY_42"
	now := time.Now().UTC()

	makeCard := func(session, id, tool, body string, edit func(*proto.Interaction)) proto.Interaction {
		ix := proto.Interaction{
			ID:             id,
			MachineID:      "server",
			SessionID:      session,
			Kind:           proto.IxPermission,
			ToolName:       tool,
			OutwardWrite:   true,
			RequiresReview: true,
			DecisionClass:  proto.DecisionOutward,
			Summary:        "Example IM: send to design: " + body,
			EditableText:   body,
			ToolInput:      json.RawMessage(`{"to":"design","text":` + string(marshalTestJSON(t, body)) + `}`),
			MessagePreview: extensionOutwardPreview(tool, body),
			CreatedAt:      now,
			ExpiresAt:      now.Add(15 * time.Minute),
		}
		if edit != nil {
			edit(&ix)
		}
		ix.EnforceMessagePreviewReviewFloor()
		return ix
	}

	t.Run("default_true_keeps_owner_card_on_prepared_and_legacy_ask", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, permissions.OrchestrationAutonomous)
		svc.SetExtensions(&outwardExt{})
		ix := makeCard("main-sess", "ix_ext_def_1", "exampleim_send", secretBody, nil)
		applied := false
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = svc.AskPreparedCard(wctx, ix, approval.Operation{
				OwnerOnly:              true,
				OutwardUserConfirmable: true,
				Apply: func(context.Context, proto.Resolution) (string, error) {
					applied = true
					return "sent", nil
				},
			})
		}()
		card := waitForCard(t, hub)
		if card.ID != "ix_ext_def_1" || applied {
			t.Fatalf("default confirm=true: card=%q applied=%v", card.ID, applied)
		}
		cancel()
		<-done

		// Legacy AskCard also waits for the owner by default.
		lctx, lcancel := context.WithTimeout(ctx, 5*time.Second)
		defer lcancel()
		ldone := make(chan proto.Resolution, 1)
		go func() {
			r, _ := svc.AskCard(lctx, makeCard("main-sess", "ix_ext_def_legacy", "exampleim_send", secretBody, nil))
			ldone <- r
		}()
		lcard := waitForCard(t, hub)
		if lcard.ID != "ix_ext_def_legacy" {
			t.Fatalf("legacy card = %q, want ix_ext_def_legacy", lcard.ID)
		}
		lcancel()
		<-ldone
	})

	t.Run("off_allows_prepared_and_legacy_with_redacted_audit", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
		svc.SetExtensions(&outwardExt{})
		if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
			t.Fatal(err)
		}
		ix := makeCard("main-sess", "ix_ext_off_1", "exampleim_send", secretBody, nil)
		var gotRes proto.Resolution
		out, err := svc.AskPreparedCard(ctx, ix, approval.Operation{
			OwnerOnly:              true,
			OutwardUserConfirmable: true,
			Apply: func(_ context.Context, res proto.Resolution) (string, error) {
				gotRes = res
				return "Posted.", nil
			},
		})
		if err != nil || out.Clarifying || out.Text != "Posted." || !autonomy.IsAutonomousAllowed(gotRes) {
			t.Fatalf("AskPreparedCard(off) = out:%+v err:%v res:%+v", out, err, gotRes)
		}
		if hub.cardCount() != 0 {
			t.Fatalf("cardCount = %d, want 0", hub.cardCount())
		}
		list, raw := autonomousAuditList(t, svc)
		if list.Total != 1 || list.Entries[0].ToolName != "exampleim_send" {
			t.Fatalf("expected 1 autonomous audit entry, got %+v", list)
		}
		if strings.Contains(raw, secretBody) {
			t.Fatalf("autonomous audit leaked outward body: %s", raw)
		}

		// Legacy AskCard also allows autonomously when outbound_user_confirm=false and preview is on.
		r, err := svc.AskCard(ctx, makeCard("main-sess", "ix_ext_off_legacy", "exampleim_send", secretBody, nil))
		if err != nil || !autonomy.IsAutonomousAllowed(r) {
			t.Fatalf("AskCard(off) = %+v, %v", r, err)
		}
	})

	t.Run("off_keeps_every_hard_boundary", func(t *testing.T) {
		assertAsks := func(t *testing.T, name, session, tool, body string, setup func(*assistant.Service, *autonomyTestHub, *autonomyMemStore), edit func(*proto.Interaction), opEdit func(*approval.Operation)) {
			t.Helper()
			t.Run(name, func(t *testing.T) {
				svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
				svc.SetExtensions(&outwardExt{})
				if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
					t.Fatal(err)
				}
				if setup != nil {
					setup(svc, hub, st)
				}
				ix := makeCard(session, "ix_blk_"+name, tool, body, edit)
				op := approval.Operation{
					OwnerOnly:              true,
					OutwardUserConfirmable: true,
					Apply: func(context.Context, proto.Resolution) (string, error) {
						t.Errorf("%s: Apply ran without owner confirmation", name)
						return "sent", nil
					},
				}
				if opEdit != nil {
					opEdit(&op)
				}
				wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = svc.AskPreparedCard(wctx, ix, op)
				}()
				card := waitForCard(t, hub)
				if card.ID != ix.ID {
					t.Fatalf("card.ID = %q, want %q", card.ID, ix.ID)
				}
				cancel()
				<-done
			})
		}

		assertAsks(t, "plain_owner_only_not_confirmable", "main-sess", "exampleim_send", "Normal text", nil, nil, func(op *approval.Operation) {
			op.OutwardUserConfirmable = false
		})
		assertAsks(t, "external_data_tainted", "main-sess", "exampleim_send", "Forwarding update", func(svc *assistant.Service, _ *autonomyTestHub, _ *autonomyMemStore) {
			if _, err := svc.SendParams(ctx, assistant.SendParams{
				MachineID: "server", SessionID: "main-sess", Human: true,
				Params: map[string]any{"text": "shared untrusted content", "via": "share"},
			}); err != nil {
				t.Fatal(err)
			}
		}, nil, nil)
		assertAsks(t, "guest_session", "guest-sess", "exampleim_send", "Hi from guest", nil, nil, nil)
		assertAsks(t, "privacy_space", "main-sess", "exampleim_send", "Health note", func(_ *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			hub.mu.Lock()
			hub.sessions["server"][0].Cwd = "/home/dev/.persona/health"
			hub.mu.Unlock()
		}, nil, nil)
		assertAsks(t, "voice_lint_hard_block", "main-sess", "exampleim_send", "I will go ahead and delete your production config", func(svc *assistant.Service, _ *autonomyTestHub, _ *autonomyMemStore) {
			rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", `{"outbound_voice_gate":"strict"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT strict voice gate = %d %s", rec.Code, rec.Body.String())
			}
		}, nil, nil)
		assertAsks(t, "truncated_preview", "main-sess", "exampleim_send", "Long summary", nil, func(ix *proto.Interaction) {
			ix.MessagePreview.Truncated = true
		}, nil)
		assertAsks(t, "missing_preview", "main-sess", "exampleim_send", "No preview", nil, func(ix *proto.Interaction) {
			ix.MessagePreview = nil
		}, nil)
		assertAsks(t, "mentions_everyone_plain", "main-sess", "exampleim_send", "@所有人 请查看发布进展", nil, nil, nil)
		assertAsks(t, "mentions_everyone_tag", "main-sess", "exampleim_send", `<at user_id="all">所有人</at> hi`, nil, nil, nil)
		assertAsks(t, "approval_inline_preview_off", "main-sess", "exampleim_send", "Preview off", func(svc *assistant.Service, _ *autonomyTestHub, _ *autonomyMemStore) {
			rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", `{"approval_inline_preview":false}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT approval_inline_preview=false = %d %s", rec.Code, rec.Body.String())
			}
		}, nil, nil)
		assertAsks(t, "credential_tool", "main-sess", "exampleim_createApiToken", "Rotate key", nil, nil, nil)
		assertAsks(t, "lock_tool", "main-sess", "examplehome_unlock_door", "Open door", nil, nil, nil)
		assertAsks(t, "guided_mode", "main-sess", "exampleim_send", "Guided send", func(svc *assistant.Service, _ *autonomyTestHub, _ *autonomyMemStore) {
			rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", `{"orchestration_policy":"guided"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT guided = %d %s", rec.Code, rec.Body.String())
			}
		}, nil, nil)
	})
}

func marshalTestJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
