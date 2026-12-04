package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubSenderConnector struct {
	id           string
	name         string
	prepareFn    func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error)
	sendFn       func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error)
	mu           sync.Mutex
	prepareCalls int
	sent         []connector.OutboundSend
}

func (s *stubSenderConnector) ID() string   { return s.id }
func (s *stubSenderConnector) Name() string { return s.name }
func (s *stubSenderConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapOutboundSend}}
}
func (s *stubSenderConnector) PrepareOutbound(ctx context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
	s.mu.Lock()
	s.prepareCalls++
	s.mu.Unlock()
	if s.prepareFn != nil {
		return s.prepareFn(ctx, req)
	}
	return connector.OutboundPrepareResult{Supported: false}, nil
}
func (s *stubSenderConnector) SendOutbound(ctx context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
	s.mu.Lock()
	s.sent = append(s.sent, req)
	s.mu.Unlock()
	if s.sendFn != nil {
		return s.sendFn(ctx, req)
	}
	return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
}
func (s *stubSenderConnector) sentList() []connector.OutboundSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]connector.OutboundSend(nil), s.sent...)
}
func (s *stubSenderConnector) prepares() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prepareCalls
}

func TestOutboundSenderSecurityWhitelistAndNoAutoPromotion(t *testing.T) {
	t.Run("disabled default bot never auto-promotes to user and rejects unupgraded allow with 400", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:         "bot",
						Label:             "Bot (lark-cli)",
						Identity:          connector.OutboundIdentityBot,
						ChatScope:         connector.OutboundChatScopeGroup,
						ResolvedName:      "Project Group",
						Disabled:          true,
						UnavailableReason: "The bot is not in this chat.",
					}},
				}, nil
			},
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "user",
						Label:          "Me (Example)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: "feed_example_1",
						ResolvedName:   "Project Group",
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_plug_1",
					RecallAction: "outbound_send",
					Target:       map[string]string{"conversation": "feed_example_1", "account": "1"},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Deploy complete.","idempotency_key":"sec-1"}`))
			done <- err
		}()

		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing approval card")
		}
		if len(card.SenderOptions) != 2 {
			t.Fatalf("SenderOptions = %+v, want 2", card.SenderOptions)
		}
		// CRITICAL INVARIANT: DefaultSender MUST remain disabled larkcli:bot, NEVER auto-promoted to plugone:user.
		if card.DefaultSender != "larkcli:bot" {
			t.Fatalf("DefaultSender = %q, want larkcli:bot (never auto-promote to personal user)", card.DefaultSender)
		}

		handler := h.fleetHandler(http.NotFoundHandler())
		postResolve := func(body any) int {
			t.Helper()
			raw, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", bytes.NewReader(raw))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Code
		}
		yes, no := true, false

		// 1) Older client omitting selected_sender hits disabled default -> HTTP 400, card stays pending, nothing sent.
		if code := postResolve(proto.Resolution{Allow: &yes}); code != http.StatusBadRequest {
			t.Fatalf("unupgraded allow status = %d, want 400", code)
		}
		// 2) Explicitly selecting disabled option -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}); code != http.StatusBadRequest {
			t.Fatalf("disabled sender allow status = %d, want 400", code)
		}
		// 3) Unknown sender key -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "evil:user"}); code != http.StatusBadRequest {
			t.Fatalf("unknown sender allow status = %d, want 400", code)
		}
		// 4) Always: true on SenderOptions card -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, Always: true, SelectedSender: "plugone:user"}); code != http.StatusBadRequest {
			t.Fatalf("always allow status = %d, want 400", code)
		}
		// 5) Deny carrying selected_sender -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &no, SelectedSender: "plugone:user"}); code != http.StatusBadRequest {
			t.Fatalf("deny with selected_sender status = %d, want 400", code)
		}
		// 6) Channel resolve omitting selected_sender -> rejected BEFORE consuming owner action; card stays pending.
		if _, err := h.channelResolveAt(context.Background(), "lark", card.ID, proto.Resolution{Allow: &yes}, "act_1", nil); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("channelResolveAt disabled default = %v, want errInvalidSenderSelection", err)
		}
		if _, pending := h.pendingIx(card.ID); !pending {
			t.Fatal("card was consumed after invalid sender resolutions")
		}
		if len(plugConn.sentList()) != 0 || len(botConn.sentList()) != 0 || len(st.audit) != 0 {
			t.Fatalf("invalid resolutions triggered send or audit: plug=%d bot=%d audit=%d", len(plugConn.sentList()), len(botConn.sentList()), len(st.audit))
		}

		// 7) Explicit selection of enabled plugone:user succeeds!
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "plugone:user"}); code != http.StatusOK {
			t.Fatalf("valid selected_sender status = %d, want 200", code)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("toolMessageSend failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend did not finish")
		}
		if len(plugConn.sentList()) != 1 || len(botConn.sentList()) != 0 {
			t.Fatalf("expected 1 plugone send and 0 bot sends: plug=%d bot=%d", len(plugConn.sentList()), len(botConn.sentList()))
		}
	})

	t.Run("only personal plugin available leaves DefaultSender empty and rejects omitted selected_sender", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		plugConn := &stubSenderConnector{
			id: "plugonly", name: "User Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user",
						Label:     "Me (Plugin)",
						Identity:  connector.OutboundIdentityUser,
						ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"sec-2"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if card.DefaultSender != "" {
			t.Fatalf("DefaultSender = %q, want empty when only user plugin exists", card.DefaultSender)
		}
		yes, no := true, false
		if _, err := h.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes}),
		}); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("omitted selected_sender with empty default = %v, want errInvalidSenderSelection", err)
		}
		// Cleanly deny to finish goroutine.
		if _, err := h.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend did not settle after deny")
		}
	})

	t.Run("non-sender card rejects any SelectedSender and nodeInteraction scrubs untrusted fields", func(t *testing.T) {
		yes := true
		plainCard := proto.Interaction{
			ID: "ix_plain", Kind: proto.IxPermission, EditableText: "hello",
		}
		if editedAnswerAllowed(plainCard, proto.Resolution{Allow: &yes, EditedText: "edited", SelectedSender: "plug:user"}) {
			t.Fatal("editedAnswerAllowed must reject SelectedSender on non-sender card")
		}
		if err := validateSenderSelection(plainCard, proto.Resolution{Allow: &yes, SelectedSender: "plug:user"}); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("validateSenderSelection on non-sender card = %v, want errInvalidSenderSelection", err)
		}

		// nodeInteraction scrubs forged SenderOptions and DefaultSender.
		ft := newFleetTest(t)
		s := ft.s
		forged := alwaysIx("ix_forged_sender", "conv")
		forged.SenderOptions = []proto.SenderOption{{
			Key: "evil:user", Label: "Evil", Connector: "evil", Identity: proto.OutboundIdentityUser,
		}}
		forged.DefaultSender = "evil:user"
		go func() {
			_, _ = s.nodeInteraction(context.Background(), forged)
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("nodeInteraction did not scrub SenderOptions/DefaultSender: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		no := false
		_ = s.resolve("ix_forged_sender", proto.Resolution{Allow: &no})
		ft.waitPending(0)
	})
}

func TestMessageSendExternalPluginEditMentionsPruningAndSettlement(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)

	larkConn := &stubSenderConnector{
		id: "larkcli", name: "Lark via lark-cli",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:    "bot",
					Label:        "Bot (lark-cli)",
					Identity:     connector.OutboundIdentityBot,
					ChatScope:    connector.OutboundChatScopeGroup,
					ResolvedName: "Release Group",
				}},
			}, nil
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_bot_1",
				RecallAction: "message_send",
				Target:       map[string]string{"chat": "oc_example_group", "identity": "bot"},
			}, nil
		},
	}

	plugConn := &stubSenderConnector{
		id: "plugone", name: "Example Plugin",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "user",
					Label:          "Me (Example)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "feed_release_7",
					ResolvedName:   "Release Group",
				}},
			}, nil
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_plug_777",
				RecallAction: "outbound_send",
				Target: map[string]string{
					"conversation": "feed_release_7",
					"account":      "1",
					"identity":     "bot", // hub key "user" must win
				},
			}, nil
		},
	}
	h.in.conns = []connector.Connector{larkConn, plugConn}

	// Subtest 1: Owner chooses external plugin AND edits text removing @Bob -> plugin receives XML-free text + ONLY @Alice,
	// and ledger settles under plugone with recall metadata.
	t.Run("external plugin gets xml-free edited text and only surviving mentions", func(t *testing.T) {
		done := make(chan struct {
			out string
			err error
		}, 1)
		go func() {
			out, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> and <at user_id=\"ou_example_bob\">Bob</at> please review.","idempotency_key":"plug-edit-1"}`))
			done <- struct {
				out string
				err error
			}{out, err}
		}()

		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if card.EditableText != "@Alice and @Bob please review." {
			t.Fatalf("EditableText = %q", card.EditableText)
		}
		yes := true
		if _, err := h.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{
				Allow:          &yes,
				EditedText:     "@Alice please review only.",
				SelectedSender: "plugone:user",
			}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil {
				t.Fatalf("message_send failed: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send timed out")
		}

		sent := plugConn.sentList()
		if len(sent) != 1 {
			t.Fatalf("plugone sent %d messages, want 1", len(sent))
		}
		if sent[0].Text != "@Alice please review only." || strings.Contains(sent[0].Text, "<at ") {
			t.Fatalf("plugin text = %q, want XML-free edited text", sent[0].Text)
		}
		if sent[0].ResolvedTarget != "feed_release_7" {
			t.Fatalf("ResolvedTarget = %q, want feed_release_7", sent[0].ResolvedTarget)
		}
		if len(sent[0].Mentions) != 1 || sent[0].Mentions[0].Ref != "ou_example_alice" || sent[0].Mentions[0].Name != "Alice" {
			t.Fatalf("surviving mentions = %+v, want only Alice", sent[0].Mentions)
		}
		if len(larkConn.sentList()) != 0 {
			t.Fatalf("larkcli must not be called when plugone selected: %+v", larkConn.sentList())
		}

		if len(st.audit) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(st.audit))
		}
		row := st.audit[0]
		if row.Connector != "plugone" || row.Action != "outbound_send" || row.MessageRef != "om_plug_777" {
			t.Fatalf("settled audit row = %+v", row)
		}
		var target map[string]string
		_ = json.Unmarshal(row.Target, &target)
		if target["conversation"] != "feed_release_7" || target["account"] != "1" ||
			target["identity"] != "user" || target["connector"] != "plugone" || target["chat"] != "oc_example_group" {
			t.Fatalf("settled target = %+v", target)
		}
		var through map[string]string
		_ = json.Unmarshal(row.LetThrough, &through)
		if through["selected_sender"] != "plugone:user" || through["outcome"] != "sent" ||
			through["edited_from"] != "@Alice and @Bob please review." {
			t.Fatalf("settled let_through = %+v", through)
		}
	})

	t.Run("edited allow preserves edited_text when outboundIdentity read fails", func(t *testing.T) {
		defer func() {
			_ = st.PutSetting(context.Background(), outboundIdentityKey, "bot")
		}()
		done := make(chan struct {
			out string
			err error
		}, 1)
		go func() {
			out, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Draft before identity corruption.","idempotency_key":"plug-edit-iderr-1"}`))
			done <- struct {
				out string
				err error
			}{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "corrupt"); err != nil {
			t.Fatal(err)
		}
		yes := true
		const edited = "Owner edited text kept on identity read error."
		if _, err := h.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil {
				t.Fatalf("expected outboundIdentity error, got out=%q", res.out)
			}
			if !strings.Contains(res.err.Error(), "invalid stored outward-message identity") ||
				!strings.Contains(res.err.Error(), edited) ||
				!strings.Contains(res.err.Error(), "MUST reuse the owner's edited text") {
				t.Fatalf("outboundIdentity error did not preserve edited_text: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not settle")
		}
	})

	// Subtest 2: Owner chooses built-in larkcli -> receives PR A1 <at> XML wireText.
	t.Run("builtin larkcli gets PR A1 at-XML wireText", func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> ready.","idempotency_key":"bot-xml-1"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		yes := true
		if _, err := h.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("bot send failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("bot send timed out")
		}
		sent := larkConn.sentList()
		if len(sent) != 1 || sent[0].Text != `<at user_id="ou_example_alice">Alice</at> ready.` {
			t.Fatalf("larkcli wire text = %+v", sent)
		}
	})
}

func TestMessageSendStandingGrantNeverSwitchesSenderAndFailureNeverFallsBack(t *testing.T) {
	t.Run("standing authorization never calls prepare and never switches to external plugin", func(t *testing.T) {
		h, st, larkInbox, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser,
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{larkInbox, plugConn}
		if _, err := h.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Automated update.","idempotency_key":"grant-1"}`)); err != nil {
			t.Fatalf("standing grant send failed: %v", err)
		}
		if plugConn.prepares() != 0 || len(plugConn.sentList()) != 0 {
			t.Fatalf("standing grant touched external plugin: prepares=%d sends=%d", plugConn.prepares(), len(plugConn.sentList()))
		}
		if len(larkInbox.got) != 1 {
			t.Fatalf("larkcli inbox sends = %d, want 1", len(larkInbox.got))
		}
	})

	t.Run("single-channel refusal never falls back to another sender", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		var plugCalls atomic.Int32
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeRefused, Reason: "bot removed from group"}, nil
			},
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				plugCalls.Add(1)
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Try bot only.","idempotency_key":"nofallback-1"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		yes := true
		if _, err := h.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "bot removed from group") {
				t.Fatalf("expected refusal error, got: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("send did not finish")
		}
		if plugCalls.Load() != 0 {
			t.Fatalf("refused bot send fell back to plugin (%d calls)", plugCalls.Load())
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "" || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"failed_or_unknown"`) {
			t.Fatalf("unexpected audit after refusal: %+v", st.audit)
		}
	})
}

func TestSurvivingOutboundMentionsRespectsProtectedSpans(t *testing.T) {
	prepared, err := prepareOutboundMessage(
		`<at user_id="ou_example_alice">Alice</at> and <at user_id="ou_example_bob">Bob</at> and <at user_id="all">all</at>`,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	// @Alice remains in prose; @Bob is moved inside inline code; @all is removed.
	got := survivingOutboundMentions("Hi @Alice check `@Bob` and user@Alice.example.com", prepared.bindings)
	if len(got) != 1 || got[0].Ref != "ou_example_alice" || got[0].Name != "Alice" {
		t.Fatalf("survivingOutboundMentions = %+v, want only Alice", got)
	}
	// None survive if all moved into fenced code block.
	none := survivingOutboundMentions("```\n@Alice @Bob @all\n```", prepared.bindings)
	if len(none) != 0 {
		t.Fatalf("expected 0 surviving mentions inside code fence, got %+v", none)
	}
}

// Verify connectorwire.OutboundMention helper stays aligned with prepared bindings.
var _ = connectorwire.OutboundMention{}

func TestMessageSendIdempotencyKeyAcrossSendersAndTransitions(t *testing.T) {
	newDualHub := func(t *testing.T, botSendFn, plugSendFn func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error)) (*inboxHub, *outboundMemoryStore, *stubSenderConnector, *stubSenderConnector) {
		t.Helper()
		h, st, _, _ := outboundTestHub(t)
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark Bot",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Lark Bot", Identity: connector.OutboundIdentityBot, ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
			sendFn: botSendFn,
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me (Plugin)", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
			sendFn: plugSendFn,
		}
		h.in.conns = []connector.Connector{botConn, plugConn}
		return h, st, botConn, plugConn
	}

	runAndApprove := func(t *testing.T, h *inboxHub, payload string, sender proto.SenderKey) error {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send", json.RawMessage(payload))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing approval card")
		}
		yes := true
		if _, err := h.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: sender}),
		}); err != nil {
			t.Fatalf("answer failed: %v", err)
		}
		select {
		case err := <-done:
			return err
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend timed out")
			return nil
		}
	}

	t.Run("cross-sender retry with same idempotency_key cannot double-send", func(t *testing.T) {
		h, _, botConn, plugConn := newDualHub(t,
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_bot_1"}, nil
			},
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_plug_dup"}, nil
			},
		)
		payload := `{"channel":"larkcli","target":"oc_example_group","text":"Deploy done.","idempotency_key":"idem-cross-1"}`
		if err := runAndApprove(t, h, payload, "larkcli:bot"); err != nil {
			t.Fatalf("first send failed: %v", err)
		}
		if err := runAndApprove(t, h, payload, "plugone:user"); !errors.Is(err, errOutboundAlreadyAttempted) {
			t.Fatalf("cross-sender retry err = %v, want errOutboundAlreadyAttempted", err)
		}
		if len(botConn.sentList()) != 1 || len(plugConn.sentList()) != 0 {
			t.Fatalf("double-send occurred: bot=%d plug=%d", len(botConn.sentList()), len(plugConn.sentList()))
		}
		// Verify RequestKey equals intent-level sendID (not hashed with chosen.Key).
		wantKey := "outbound:" + namedClientID("server\ns1\nidem-cross-1")
		if gotKey := botConn.sentList()[0].RequestKey; gotKey != wantKey {
			t.Fatalf("RequestKey = %q, want intent-level %q", gotKey, wantKey)
		}
	})

	t.Run("SendStateUnknown is preserved when retrying on a different sender", func(t *testing.T) {
		h, _, botConn, plugConn := newDualHub(t,
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeUnknown, Reason: "timed out"}, nil
			},
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_plug_bypass"}, nil
			},
		)
		payload := `{"channel":"larkcli","target":"oc_example_group","text":"Uncertain send.","idempotency_key":"idem-unk-1"}`
		if err := runAndApprove(t, h, payload, "larkcli:bot"); err == nil {
			t.Fatal("expected unknown error on first send")
		}
		if err := runAndApprove(t, h, payload, "plugone:user"); !errors.Is(err, errOutboundAlreadyAttempted) {
			t.Fatalf("retry after SendStateUnknown on another sender err = %v, want errOutboundAlreadyAttempted", err)
		}
		if len(botConn.sentList()) != 1 || len(plugConn.sentList()) != 0 {
			t.Fatalf("SendStateUnknown bypassed via sender switch: bot=%d plug=%d", len(botConn.sentList()), len(plugConn.sentList()))
		}
	})

	t.Run("standing grant send deduplicates later manual approval on another sender", func(t *testing.T) {
		h, st, legacyConn, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		payload := `{"channel":"larkcli","target":"oc_example_group","text":"Status update.","idempotency_key":"idem-grant-1"}`
		if _, err := h.runTool(context.Background(), "server", "s1", "message_send", json.RawMessage(payload)); err != nil {
			t.Fatalf("standing grant send failed: %v", err)
		}
		if len(legacyConn.got) != 1 {
			t.Fatalf("legacy grant sends = %d, want 1", len(legacyConn.got))
		}
		// Revoke grant and attach an OutboundSender plugin; retrying same key on card must hit ClaimSend dedup.
		if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2}); err != nil {
			t.Fatal(err)
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me (Plugin)", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_dup"}, nil
			},
		}
		h.in.conns = []connector.Connector{plugConn}
		if err := runAndApprove(t, h, payload, "plugone:user"); !errors.Is(err, errOutboundAlreadyAttempted) {
			t.Fatalf("grant->card retry err = %v, want errOutboundAlreadyAttempted", err)
		}
		if len(plugConn.sentList()) != 0 {
			t.Fatalf("grant->card transition double-sent via plugin (%d calls)", len(plugConn.sentList()))
		}
	})
}

func TestMessageSendExternalPluginEditByteLimitThreadMergeAndDefaultIdentityDefense(t *testing.T) {
	// m2: chooseDefaultSender must verify opt.Identity matches preferredIdentity, not only OptionKey.
	spoofedBotKey := []assistantwire.InboxOutboundOption{{
		Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityUser,
	}}
	if got := chooseDefaultSender(spoofedBotKey, "larkcli", "bot"); got != "" {
		t.Fatalf("chooseDefaultSender accepted mismatched identity for OptionKey=bot: %q", got)
	}

	h, st, _, _ := outboundTestHub(t)
	var sendMode atomic.Int32
	plugConn := &stubSenderConnector{
		id: "plugone", name: "Example Plugin",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "user",
					Label:          "Me (Plugin)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "feed_example_8",
				}},
			}, nil
		},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			if sendMode.Load() == 1 {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeAlreadyDelivered,
					MessageRef:   "om_already_replay",
					RecallAction: "outbound_send",
					Target:       map[string]string{"conversation": req.ResolvedTarget, "thread": "omt_plugin_thread"},
				}, nil
			}
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_long_edit",
				RecallAction: "outbound_send",
				Target:       map[string]string{"conversation": req.ResolvedTarget, "thread": "omt_plugin_thread"},
			}, nil
		},
	}
	h.in.conns = []connector.Connector{plugConn}

	// m1 + M6: Edited XML-free text is 15995 bytes with @Alice (which WOULD exceed 16000 bytes
	// if larkcli <at user_id="..."> XML expansion were applied). Must succeed on external plugin
	// and preserve plugin-returned target["thread"].
	nearLimitEdit := "@Alice " + strings.Repeat("x", maxOutboundMessageBytes-len("@Alice ")-5)
	done := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := h.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hi <at user_id=\"ou_example_alice\">Alice</at>","idempotency_key":"m1-long-1"}`))
		done <- struct {
			out string
			err error
		}{out, err}
	}()
	card, ok := awaitCard(h.Service)
	if !ok {
		t.Fatal("missing card")
	}
	yes := true
	if _, err := h.Action(context.Background(), Action{
		Op: "answer", InteractionID: card.ID,
		Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "plugone:user", EditedText: nearLimitEdit}),
	}); err != nil {
		t.Fatalf("edited external plugin answer failed: %v", err)
	}
	res := <-done
	if res.err != nil {
		t.Fatalf("near-16000-byte XML-free edit for external plugin failed: %v", res.err)
	}
	if !strings.Contains(res.out, `"edited":true`) {
		t.Fatalf("tool output = %q, want edited:true", res.out)
	}
	sent := plugConn.sentList()
	if len(sent) != 1 || sent[0].Text != nearLimitEdit || len(sent[0].Mentions) != 1 || sent[0].Mentions[0].Ref != "ou_example_alice" {
		t.Fatalf("external plugin received unexpected send: %+v", sent)
	}
	if len(st.audit) != 1 {
		t.Fatalf("audit count = %d, want 1", len(st.audit))
	}
	var mergedTarget map[string]string
	_ = json.Unmarshal(st.audit[0].Target, &mergedTarget)
	if mergedTarget["thread"] != "omt_plugin_thread" || mergedTarget["conversation"] != "feed_example_8" {
		t.Fatalf("plugin target[thread] clobbered or missing: %+v", mergedTarget)
	}
	var through map[string]string
	_ = json.Unmarshal(st.audit[0].LetThrough, &through)
	if through["edited_from"] != "Hi @Alice" {
		t.Fatalf("edited_from = %q, want %q", through["edited_from"], "Hi @Alice")
	}

	// M6: OutboundOutcomeAlreadyDelivered also settles message_ref, recall_action, and target.
	sendMode.Store(1)
	done2 := make(chan error, 1)
	go func() {
		_, err := h.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Replay check","idempotency_key":"m6-already-1"}`))
		done2 <- err
	}()
	card2, ok := awaitCard(h.Service)
	if !ok {
		t.Fatal("missing second card")
	}
	if _, err := h.Action(context.Background(), Action{
		Op: "answer", InteractionID: card2.ID,
		Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "plugone:user"}),
	}); err != nil {
		t.Fatalf("second answer failed: %v", err)
	}
	if err := <-done2; err == nil {
		t.Fatal("expected already_delivered error")
	}
	if len(st.audit) != 2 || st.audit[1].MessageRef != "om_already_replay" || st.audit[1].Action != "outbound_send" {
		t.Fatalf("already_delivered settlement = %+v", st.audit[1])
	}
}

func TestOutboundSenderIngressScrubbingAllEntryPoints(t *testing.T) {
	spoofOpts := []proto.SenderOption{{
		Key: "evil:user", Label: "Evil", Connector: "evil", Identity: proto.OutboundIdentityUser,
	}}
	no := false

	t.Run("syncCodexInteractions scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		raw, _ := json.Marshal(map[string]any{
			"interactions": []proto.Interaction{{
				ID:            "ix_codex_spoof",
				MachineID:     "mac",
				SessionID:     "s1",
				Kind:          proto.IxPermission,
				ToolName:      "Bash",
				OutwardWrite:  true,
				SenderOptions: spoofOpts,
				DefaultSender: "evil:user",
				CreatedAt:     time.Now().UTC(),
				ExpiresAt:     time.Now().UTC().Add(time.Minute),
			}},
		})
		ft.s.syncCodexInteractions("mac", raw)
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("syncCodexInteractions leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
	})

	t.Run("askHub scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		forged := proto.Interaction{
			ID:            "ix_askhub_spoof",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "mail_send",
			SenderOptions: spoofOpts,
			DefaultSender: "evil:user",
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().UTC().Add(time.Minute),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ft.s.askHub(context.Background(), forged)
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("askHub leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		_ = ft.s.resolve("ix_askhub_spoof", proto.Resolution{Allow: &no})
		<-done
	})

	t.Run("AskPreparedCard scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		forged := proto.Interaction{
			ID:            "ix_prep_spoof",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "persona_settings",
			SenderOptions: spoofOpts,
			DefaultSender: "evil:user",
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().UTC().Add(time.Minute),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ft.s.AskPreparedCard(context.Background(), forged, approvalops.Operation{
				Apply: func(context.Context, proto.Resolution) (string, error) { return "ok", nil },
			})
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("AskPreparedCard leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		_ = ft.s.resolve("ix_prep_spoof", proto.Resolution{Allow: &no})
		<-done
	})

	t.Run("askPreparedHub scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		bh := &BusHub{svc: ft.s}
		forged := proto.Interaction{
			ID:            "ix_prephub_spoof",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "persona_settings",
			SenderOptions: spoofOpts,
			DefaultSender: "evil:user",
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().UTC().Add(time.Minute),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = bh.askPreparedHub(context.Background(), forged, "scope:test")
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("askPreparedHub leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		_ = ft.s.resolve("ix_prephub_spoof", proto.Resolution{Allow: &no})
		<-done
	})
}

func TestNonSenderResolutionPathsRejectSelectedSenderWithoutSideEffects(t *testing.T) {
	t.Run("resolveOwnerProposalAt rejects SelectedSender with errInvalidSenderSelection before errOwnerActionProof", func(t *testing.T) {
		ft := newFleetTest(t)
		yes := true
		ix := proto.Interaction{
			ID:              "ix_owner_prop",
			Kind:            proto.IxPermission,
			OwnerProposal:   true,
			ApprovalBatchID: "oab_example",
		}
		err := ft.s.resolveOwnerProposalAt(context.Background(), ix, proto.Resolution{
			Allow:          &yes,
			SelectedSender: "evil:user",
		}, ownerReplyProof{}, nil)
		if !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("resolveOwnerProposalAt err = %v, want errInvalidSenderSelection", err)
		}
	})

	t.Run("sessionReviewResolve and sessionReviewAction reject SelectedSender and EditedText before delivery", func(t *testing.T) {
		fx := newSessionReviewFixture(t)
		ctx := context.Background()
		e := sessionReview{
			ID:        sessionReviewPrefix + "sec1",
			MachineID: sessionReviewMachine,
			SessionID: sessionReviewSource,
			State:     sessionReviewPending,
			StartedAt: time.Now().UTC(),
		}
		if err := fx.ft.s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
			doc.Reviews = append(doc.Reviews, e)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		_, ix, err := fx.ft.s.sessionReviewForAnswer(ctx, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		sendAns := map[string]string{ix.Questions[0].Question: ix.Questions[0].Options[0].Label}

		post := func(res proto.Resolution) int {
			raw, _ := json.Marshal(res)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+e.ID+"/resolve", bytes.NewReader(raw))
			rec := httptest.NewRecorder()
			fx.handler.ServeHTTP(rec, req)
			return rec.Code
		}
		if code := post(proto.Resolution{Answers: sendAns, SelectedSender: "plug:user"}); code != http.StatusBadRequest {
			t.Fatalf("sessionReview HTTP resolve with SelectedSender status = %d, want 400", code)
		}
		if code := post(proto.Resolution{Answers: sendAns, EditedText: "spoof"}); code != http.StatusBadRequest {
			t.Fatalf("sessionReview HTTP resolve with EditedText status = %d, want 400", code)
		}
		if handled, err := fx.ft.s.sessionReviewAction(ctx, e.ID, proto.Resolution{Answers: sendAns, SelectedSender: "plug:user"}); !handled || !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("sessionReviewAction with SelectedSender = (%v, %v), want (true, errInvalidSenderSelection)", handled, err)
		}
		if handled, err := fx.ft.s.sessionReviewAction(ctx, e.ID, proto.Resolution{Answers: sendAns, EditedText: "spoof"}); !handled || !errors.Is(err, errInvalidEditedAnswer) {
			t.Fatalf("sessionReviewAction with EditedText = (%v, %v), want (true, errInvalidEditedAnswer)", handled, err)
		}
		fx.ft.f.mu.Lock()
		sentCount := len(fx.ft.f.agentSent)
		fx.ft.f.mu.Unlock()
		if sentCount != 0 {
			t.Fatalf("invalid session review resolutions triggered %d deliveries, want 0", sentCount)
		}
	})

	t.Run("toolLoopAnswer and workAnswerCommit reject SelectedSender before state mutation", func(t *testing.T) {
		ft := newFleetTest(t)
		if handled, err := ft.s.toolLoopAnswer(context.Background(), toolLoopCardPrefix+"1", proto.Resolution{
			SelectedSender: "plug:user",
		}); !handled || !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("toolLoopAnswer with SelectedSender = (%v, %v), want (true, errInvalidSenderSelection)", handled, err)
		}
		commitCalled := false
		if handled, err := ft.s.workAnswerCommit(context.Background(), workCardPrefix+"1", proto.Resolution{
			SelectedSender: "plug:user",
		}, func() error {
			commitCalled = true
			return nil
		}); !handled || !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("workAnswerCommit with SelectedSender = (%v, %v), want (true, errInvalidSenderSelection)", handled, err)
		}
		if commitCalled {
			t.Fatal("workAnswerCommit invoked commit callback on invalid SelectedSender")
		}
	})
}

func TestMessageSendForwardsPhase2DispatchTarget(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)

	var (
		gotSendTarget string
		gotSendRes    string
	)
	resolver := &stubSenderConnector{
		id: "larkcli", name: "Lark via lark-cli",
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported:       true,
				CanonicalTarget: "oc_example_canonical_group",
				Options: []connector.OutboundOption{{
					OptionKey:      "bot",
					Label:          "Bot (lark-cli)",
					Identity:       connector.OutboundIdentityBot,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: req.Target,
					ResolvedName:   "Original Group",
				}},
			}, nil
		},
	}
	phase2Peer := &stubSenderConnector{
		id: "peerplug", name: "Phase 2 Peer",
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			if req.Target != "oc_example_canonical_group" {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:         "user",
						Label:             "Me (Peer)",
						Identity:          connector.OutboundIdentityUser,
						Disabled:          true,
						UnavailableReason: "needs canonical target",
					}},
				}, nil
			}
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "user",
					Label:          "Me (Peer)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "feed_canonical_77",
					ResolvedName:   "Canonical Group",
				}},
			}, nil
		},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			gotSendTarget = req.Target
			gotSendRes = req.ResolvedTarget
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_phase2_sent_1",
				RecallAction: "outbound_send",
				Target:       map[string]string{"conversation": req.ResolvedTarget},
			}, nil
		},
	}
	h.in.conns = []connector.Connector{resolver, phase2Peer}

	done := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := h.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_alias_group","text":"Dispatch via phase 2","idempotency_key":"phase2-dispatch-1"}`))
		done <- struct {
			out string
			err error
		}{out, err}
	}()

	card, ok := awaitCard(h.Service)
	if !ok {
		t.Fatal("missing approval card")
	}
	yes := true
	if err := h.resolve(card.ID, proto.Resolution{Allow: &yes, SelectedSender: "peerplug:user"}); err != nil {
		t.Fatalf("resolve phase-2 peer: %v", err)
	}
	res := <-done
	if res.err != nil {
		t.Fatalf("message_send failed: %v (out=%q)", res.err, res.out)
	}
	if gotSendTarget != "oc_example_canonical_group" || gotSendRes != "feed_canonical_77" {
		t.Fatalf("phase-2 dispatch sent Target=%q ResolvedTarget=%q, want oc_example_canonical_group / feed_canonical_77",
			gotSendTarget, gotSendRes)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.audit) != 1 {
		t.Fatalf("sent_as_user rows = %d, want 1", len(st.audit))
	}
	var ledgerTarget map[string]string
	if err := json.Unmarshal(st.audit[0].Target, &ledgerTarget); err != nil {
		t.Fatal(err)
	}
	if ledgerTarget["chat"] != "oc_example_canonical_group" {
		t.Fatalf("ledger target.chat = %q, want oc_example_canonical_group", ledgerTarget["chat"])
	}
}

func TestMessageSendNumericUserIDDualConnectorParityAndReplay(t *testing.T) {
	newDualHub := func(t *testing.T, cliDisabled bool) (*inboxHub, *stubSenderConnector, *stubSenderConnector) {
		t.Helper()
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)
		larkPlug := &stubSenderConnector{
			id: "lark", name: "Feishu Connector",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported:       true,
					CanonicalTarget: "oc_synthetic_group",
					Options: []connector.OutboundOption{{
						OptionKey:      "acct:1:user",
						Label:          "Me (Alice)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						Detail:         "Synthetic Release Group",
						ResolvedTarget: "700123456",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, _ connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "700999001"}, nil
			},
		}
		larkCLI := &stubSenderConnector{
			id: "larkcli", name: "Lark CLI",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				opt := connector.OutboundOption{
					OptionKey:      "bot",
					Label:          "Bot (lark-cli)",
					Identity:       connector.OutboundIdentityBot,
					ChatScope:      connector.OutboundChatScopeGroup,
					Detail:         "Synthetic Release Group",
					ResolvedTarget: "oc_synthetic_group",
					Disabled:       cliDisabled,
				}
				if cliDisabled {
					opt.UnavailableReason = "Bot not in chat"
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options:   []connector.OutboundOption{opt},
				}, nil
			},
			sendFn: func(_ context.Context, _ connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_synthetic_1"}, nil
			},
		}
		h.in.conns = []connector.Connector{larkPlug, larkCLI}
		return h, larkPlug, larkCLI
	}

	rawArgs := func(key string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{
			"channel": "lark",
			"target":  "oc_synthetic_group",
			"text":    "@Alice Chen @Bob please check",
			"mentions": []map[string]string{
				{"user_id": "7000000000000000001", "name": "Alice Chen"},
				{"user_id": "ou_synthetic_bob", "name": "Bob"},
			},
			"idempotency_key": key,
		})
		return b
	}

	t.Run("lark connector receives numeric Ref directly while larkcli option surfaces plain-text hint", func(t *testing.T) {
		h, larkPlug, larkCLI := newDualHub(t, false)
		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send", rawArgs("dual-num-lark-1"))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		var cliOpt, plugOpt *proto.SenderOption
		for i := range card.SenderOptions {
			switch card.SenderOptions[i].Connector {
			case "larkcli":
				cliOpt = &card.SenderOptions[i]
			case "lark":
				plugOpt = &card.SenderOptions[i]
			}
		}
		if cliOpt == nil || plugOpt == nil {
			t.Fatalf("missing sender options: %+v", card.SenderOptions)
		}
		if !strings.Contains(cliOpt.Hint, "@Alice Chen") || strings.Contains(cliOpt.Hint, "@Bob") {
			t.Fatalf("larkcli option hint = %q, want plain-text hint for @Alice Chen only", cliOpt.Hint)
		}
		if plugOpt.Hint != "" {
			t.Fatalf("lark connector option should have empty hint, got %q", plugOpt.Hint)
		}

		// Owner edits into CJK prose and picks lark connector -> numeric Ref passes straight through, XML-free text.
		yes := true
		if err := h.resolve(card.ID, proto.Resolution{
			Allow:          &yes,
			SelectedSender: "lark:acct:1:user",
			EditedText:     "请@Alice Chen今天看下，抄送 @Bob",
		}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(larkCLI.sentList()) != 0 || len(larkPlug.sentList()) != 1 {
			t.Fatalf("sent counts: plug=%d cli=%d", len(larkPlug.sentList()), len(larkCLI.sentList()))
		}
		sent := larkPlug.sentList()[0]
		if sent.Text != "请@Alice Chen今天看下，抄送 @Bob" {
			t.Fatalf("lark text = %q", sent.Text)
		}
		if len(sent.Mentions) != 2 || sent.Mentions[0].Ref != "7000000000000000001" || sent.Mentions[1].Ref != "ou_synthetic_bob" {
			t.Fatalf("lark mentions = %+v, want numeric Alice Chen + ou Bob", sent.Mentions)
		}
	})

	t.Run("choosing larkcli degrades numeric Ref to plain text with zero numeric <at> XML and survives durable replay", func(t *testing.T) {
		prevWait := approvalInitialWait
		approvalInitialWait = 15 * time.Millisecond
		t.Cleanup(func() { approvalInitialWait = prevWait })

		h, larkPlug, larkCLI := newDualHub(t, false)
		done := make(chan struct {
			out string
			err error
		}, 1)
		go func() {
			out, err := h.runTool(context.Background(), "server", "s1", "message_send", rawArgs("dual-num-cli-replay"))
			done <- struct {
				out string
				err error
			}{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		// Let tool call detach so resolution runs through executeDurableMessageSend (durable replay path).
		res := <-done
		if res.err != nil || res.out != approvalops.WaitingText {
			t.Fatalf("expected detached waiting, got out=%q err=%v", res.out, res.err)
		}
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})

		yes := true
		if err := h.resolve(card.ID, proto.Resolution{
			Allow:          &yes,
			SelectedSender: "larkcli:bot",
			EditedText:     "请@Alice Chen今天看下，抄送 @Bob",
		}); err != nil {
			t.Fatal(err)
		}
		_ = waitFakeApprovalResult(t, h.f, card.ID)
		if len(larkPlug.sentList()) != 0 || len(larkCLI.sentList()) != 1 {
			t.Fatalf("sent counts: plug=%d cli=%d", len(larkPlug.sentList()), len(larkCLI.sentList()))
		}
		sent := larkCLI.sentList()[0]
		want := `请@Alice Chen今天看下，抄送 <at user_id="ou_synthetic_bob">Bob</at>`
		if sent.Text != want {
			t.Fatalf("larkcli durable replay text = %q, want %q", sent.Text, want)
		}
		if strings.Contains(sent.Text, "7000000000000000001") {
			t.Fatalf("larkcli emitted illegal numeric <at> XML: %q", sent.Text)
		}
		if len(sent.Mentions) != 1 || sent.Mentions[0].Ref != "ou_synthetic_bob" {
			t.Fatalf("larkcli durable replay mentions = %+v, want only ou_synthetic_bob", sent.Mentions)
		}
	})

	t.Run("disabled larkcli option never leaks degradation hint and composite preview separates bound vs plain-text", func(t *testing.T) {
		h, _, _ := newDualHub(t, true)
		done := make(chan error, 1)
		go func() {
			_, err := h.runTool(context.Background(), "server", "s1", "message_send", rawArgs("dual-num-disabled-cli"))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		for _, opt := range card.SenderOptions {
			if opt.Connector == "larkcli" && (!opt.Disabled || opt.Hint != "") {
				t.Fatalf("disabled larkcli option leaked hint: %+v", opt)
			}
		}
		no := false
		_ = h.resolve(card.ID, proto.Resolution{Allow: &no, Reason: "test cleanup"})
		<-done

		validated, err := validateCompositeBotMessage(&compositeBotMessage{
			Channel:  "larkcli",
			Identity: "bot",
			Target:   "oc_synthetic_group",
			Text:     `<at user_id="7000000000000000001">Alice Chen</at> <at user_id="ou_synthetic_bob">Bob</at> please check`,
		})
		if err != nil {
			t.Fatalf("validateCompositeBotMessage: %v", err)
		}
		if strings.Contains(validated.Text, "7000000000000000001") {
			t.Fatalf("validated composite text emitted illegal numeric <at> XML: %q", validated.Text)
		}
		if len(validated.PlainTextMentions) != 1 || validated.PlainTextMentions[0] != "@Alice Chen" {
			t.Fatalf("validated PlainTextMentions = %v, want [@Alice Chen]", validated.PlainTextMentions)
		}
		cloned := cloneCompositeBotMessages([]*compositeBotMessage{validated})
		validated.PlainTextMentions[0] = "@Mutated"
		preview := formatCompositeFollowUpPreview(i18n.En, 0, "Confirm", cloned[0], "Synthetic Release Group (oc_synthetic_group)", false)
		if !strings.Contains(preview, "Mentions: @Bob") || !strings.Contains(preview, "Plain-text @ (no real mention): @Alice Chen") {
			t.Fatalf("composite preview after validateCompositeBotMessage = %q, want both bound @Bob and plain-text @Alice Chen", preview)
		}
	})

	t.Run("true restart recovery via executeDurableMessageSend preserves lark numeric Ref and larkcli plain-text degradation", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			selectedSender proto.SenderKey
			wantText       string
			wantRefs       []string
		}{
			{
				name:           "lark connector replay",
				selectedSender: "lark:acct:1:user",
				wantText:       "请@Alice Chen今天看下，抄送 @Bob",
				wantRefs:       []string{"7000000000000000001", "ou_synthetic_bob"},
			},
			{
				name:           "larkcli connector replay",
				selectedSender: "larkcli:bot",
				wantText:       `请@Alice Chen今天看下，抄送 <at user_id="ou_synthetic_bob">Bob</at>`,
				wantRefs:       []string{"ou_synthetic_bob"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, larkPlug, larkCLI := newDualHub(t, false)
				in := messageSendInput{
					Channel: "lark",
					Target:  "oc_synthetic_group",
					Text:    "@Alice Chen @Bob please check",
					Key:     "durable-restart-" + string(tc.selectedSender),
					Mentions: []outboundMention{
						{UserID: "7000000000000000001", Name: "Alice Chen"},
						{UserID: "ou_synthetic_bob", Name: "Bob"},
					},
				}
				meta := messageSendDurableMeta{
					SendID:   "send-" + string(tc.selectedSender),
					Scenario: "assistant_message",
					Identity: "bot",
					PrepOptions: []assistantwire.InboxOutboundOption{
						{
							Key:            "lark:acct:1:user",
							Connector:      "lark",
							OptionKey:      "acct:1:user",
							Label:          "Me (Alice)",
							Identity:       connectorwire.OutboundIdentityUser,
							ChatScope:      connectorwire.OutboundChatScopeGroup,
							DispatchTarget: "oc_synthetic_group",
							ResolvedTarget: "700123456",
						},
						{
							Key:            "larkcli:bot",
							Connector:      "larkcli",
							OptionKey:      "bot",
							Label:          "Bot (lark-cli)",
							Identity:       connectorwire.OutboundIdentityBot,
							ChatScope:      connectorwire.OutboundChatScopeGroup,
							DispatchTarget: "oc_synthetic_group",
							ResolvedTarget: "oc_synthetic_group",
						},
					},
				}
				now := time.Now().UTC()
				ix := proto.Interaction{
					ID:            "ix_restart_" + string(tc.selectedSender),
					DecisionClass: proto.DecisionOutward,
					CreatedAt:     now,
					ExpiresAt:     now.Add(time.Hour),
				}
				durable := buildMessageSendDurable("server", "s1", in, meta, ix, "replaced", "denied", "unanswered")
				if durable == nil {
					t.Fatal("buildMessageSendDurable returned nil")
				}
				yes := true
				if _, err := h.executeDurableMessageSend(context.Background(), *durable, proto.Resolution{
					Allow:          &yes,
					SelectedSender: tc.selectedSender,
					EditedText:     "请@Alice Chen今天看下，抄送 @Bob",
				}); err != nil {
					t.Fatalf("executeDurableMessageSend: %v", err)
				}
				var sent connector.OutboundSend
				if tc.selectedSender == "lark:acct:1:user" {
					if len(larkPlug.sentList()) != 1 || len(larkCLI.sentList()) != 0 {
						t.Fatalf("sent counts: plug=%d cli=%d", len(larkPlug.sentList()), len(larkCLI.sentList()))
					}
					sent = larkPlug.sentList()[0]
				} else {
					if len(larkCLI.sentList()) != 1 || len(larkPlug.sentList()) != 0 {
						t.Fatalf("sent counts: plug=%d cli=%d", len(larkPlug.sentList()), len(larkCLI.sentList()))
					}
					sent = larkCLI.sentList()[0]
					if strings.Contains(sent.Text, "7000000000000000001") {
						t.Fatalf("larkcli emitted illegal numeric <at> XML: %q", sent.Text)
					}
				}
				if sent.Text != tc.wantText {
					t.Fatalf("replay text = %q, want %q", sent.Text, tc.wantText)
				}
				if len(sent.Mentions) != len(tc.wantRefs) {
					t.Fatalf("replay mentions = %+v, want refs %v", sent.Mentions, tc.wantRefs)
				}
				for i, ref := range tc.wantRefs {
					if sent.Mentions[i].Ref != ref {
						t.Fatalf("replay mentions[%d].Ref = %q, want %q", i, sent.Mentions[i].Ref, ref)
					}
				}
			})
		}
	})
}

type langCarrierRecorder struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (r *langCarrierRecorder) Lang() i18n.Lang { return r.lang }

func TestMessageSendAndInboxSendersRealLarkCLIConnectorHintParity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake lark-cli script requires POSIX /bin/sh")
	}
	if !cliport.Available(moduleswitch.Set{}) {
		t.Skip("lark module not registered in this build")
	}
	bin := filepath.Join(t.TempDir(), "fake-lark-real-hint.sh")
	script := `#!/bin/sh
set -eu
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_synthetic_owner","userName":"Synthetic Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user"]}}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_synthetic_group","name":"Synthetic Team","chat_mode":"group","chat_type":"group"}}'
  exit 0
fi
printf '%s\n' '{}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	realCLI := cliport.NewConnector(cliwire.Config{Bin: bin, Profile: "example", Timeout: 10 * time.Second})
	larkPlug := &stubSenderConnector{
		id: "lark", name: "Feishu Connector",
		prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported:       true,
				CanonicalTarget: "oc_synthetic_group",
				Options: []connector.OutboundOption{{
					OptionKey:      "acct:2:user",
					Label:          "Me (Synthetic)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					Detail:         "Synthetic Team",
					ResolvedTarget: "700123456",
				}},
			}, nil
		},
	}

	// 1. toolMessageSend across en / zh-Hans / ja with >80-rune disambiguated mention names and
	//    cross-channel reply_as_new (>200 runes total): single localized hint, zero bilingual/truncation duplicate.
	longName := strings.Repeat("LongUser", 10) // 80 runes; disambiguated token exceeds 80 runes
	for _, tc := range []struct {
		lang       i18n.Lang
		wantPrefix string
	}{
		{i18n.En, "Sent as plain text via lark-cli (no real mention):"},
		{i18n.ZhHans, "通过 lark-cli 发送时，"},
		{i18n.Ja, "lark-cli 経由で送信すると、"},
	} {
		t.Run("toolMessageSend_"+string(tc.lang), func(t *testing.T) {
			h, _, _, _ := outboundTestHub(t)
			h.f.hello.Locale = string(tc.lang)
			h.in.conns = []connector.Connector{larkPlug, realCLI}

			raw, _ := json.Marshal(map[string]any{
				"channel":         "lark",
				"target":          "oc_synthetic_group",
				"reply_to":        "700999",
				"text":            `<at user_id="7000000000000000001">` + longName + `</at> <at user_id="7000000000000000002">` + longName + `</at> check`,
				"idempotency_key": "real-cli-hint-" + string(tc.lang),
			})
			done := make(chan error, 1)
			go func() {
				_, err := h.runTool(context.Background(), "server", "s1", "message_send", raw)
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok {
				t.Fatal("missing card")
			}
			sawCLI := false
			for _, opt := range card.SenderOptions {
				if opt.Connector != "larkcli" || opt.Disabled {
					continue
				}
				sawCLI = true
				if count := strings.Count(opt.Hint, tc.wantPrefix); count != 1 {
					t.Fatalf("lang=%s option %s hint prefix count = %d, want 1; hint = %q", tc.lang, opt.Key, count, opt.Hint)
				}
				// Ensure no other locale leaked into the hint.
				for _, other := range []string{"Sent as plain text via lark-cli", "通过 lark-cli 发送时，", "lark-cli 経由で送信すると、"} {
					if !strings.HasPrefix(tc.wantPrefix, other) && !strings.HasPrefix(other, tc.wantPrefix) && strings.Contains(opt.Hint, other) {
						t.Fatalf("lang=%s option %s bilingual duplicate leaked %q in hint %q", tc.lang, opt.Key, other, opt.Hint)
					}
				}
			}
			if !sawCLI {
				t.Fatalf("missing enabled larkcli options: %+v", card.SenderOptions)
			}
			no := false
			_ = h.resolve(card.ID, proto.Resolution{Allow: &no, Reason: "cleanup"})
			<-done
		})

		t.Run("inbox_senders_"+string(tc.lang), func(t *testing.T) {
			h, _, _, _ := outboundTestHub(t)
			h.f.hello.Locale = string(i18n.ZhHans) // deliberate mismatch with HTTP Accept-Language
			h.in.conns = []connector.Connector{larkPlug, realCLI}
			h.inbox.mu.Lock()
			h.inbox.items["lark:real_hint"] = &InboxItem{
				ID: "lark:real_hint", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: time.Now().UTC(),
				Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
				Suggestion: &InboxSuggestion{
					Version: 1, Kind: SuggestReply,
					Text: "@" + longName + " please check",
					Mentions: []InboxMention{
						{ID: "7000000000000000001", Name: longName},
					},
				},
			}
			h.inbox.mu.Unlock()

			mux := h.routes()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox/lark:real_hint/senders?version=1", nil)
			rec := &langCarrierRecorder{ResponseRecorder: httptest.NewRecorder(), lang: tc.lang}
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET senders lang=%s = %d %s", tc.lang, rec.Code, rec.Body.String())
			}
			var resp assistantwire.InboxSendersResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			sawCLI := false
			for _, opt := range resp.Options {
				if opt.Connector != "larkcli" || opt.Disabled {
					continue
				}
				sawCLI = true
				if count := strings.Count(opt.Hint, tc.wantPrefix); count != 1 {
					t.Fatalf("lang=%s senders option %s hint prefix count = %d, want 1; hint = %q", tc.lang, opt.Key, count, opt.Hint)
				}
				for _, other := range []string{"Sent as plain text via lark-cli", "通过 lark-cli 发送时，", "lark-cli 経由で送信すると、"} {
					if !strings.HasPrefix(tc.wantPrefix, other) && !strings.HasPrefix(other, tc.wantPrefix) && strings.Contains(opt.Hint, other) {
						t.Fatalf("lang=%s senders option %s bilingual duplicate leaked %q in hint %q", tc.lang, opt.Key, other, opt.Hint)
					}
				}
			}
			if !sawCLI {
				t.Fatalf("missing enabled larkcli options in /senders: %+v", resp.Options)
			}
		})
	}
}
