//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type chatTitleOutboundConnector struct {
	outboundConnector
	mu      sync.Mutex
	titleFn func(ctx context.Context, target string) (string, error)
	calls   int
}

func (c *chatTitleOutboundConnector) ChatTitle(ctx context.Context, target string) (string, error) {
	c.mu.Lock()
	c.calls++
	fn := c.titleFn
	c.mu.Unlock()
	if fn == nil {
		return "", nil
	}
	return fn(ctx, target)
}

func (c *chatTitleOutboundConnector) titleCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type toolSendResult struct {
	out string
	err error
}

func startMessageSendCard(t *testing.T, s *Service, machine, session, raw string) (proto.Interaction, <-chan toolSendResult) {
	t.Helper()
	done := make(chan toolSendResult, 1)
	go func() {
		out, err := s.runTool(context.Background(), machine, session, "message_send", json.RawMessage(raw))
		done <- toolSendResult{out, err}
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("missing message_send card")
	}
	return card, done
}

func TestMessageSendCardSetsEditableTextAndSendsEditedBodyWithAudit(t *testing.T) {
	t.Run("edited allow sends edited body and records edited_from", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Original assistant draft.","idempotency_key":"edit-1"}`)
		if card.EditableText != "Original assistant draft." {
			t.Fatalf("EditableText = %q, want original draft", card.EditableText)
		}
		if !card.CanClarify || !card.NoHandBack {
			t.Fatalf("card flags: CanClarify=%v NoHandBack=%v, want both true", card.CanClarify, card.NoHandBack)
		}
		if card.AlwaysHonored == nil || *card.AlwaysHonored {
			t.Fatalf("AlwaysHonored = %v, want false", card.AlwaysHonored)
		}

		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Owner-edited update."}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil {
				t.Fatalf("edited send failed: %v", res.err)
			}
			var body struct {
				Sent   bool   `json:"sent"`
				Edited bool   `json:"edited"`
				Text   string `json:"text"`
			}
			if err := json.Unmarshal([]byte(res.out), &body); err != nil || !body.Sent || !body.Edited || body.Text != "Owner-edited update." {
				t.Fatalf("tool result = %q, err=%v", res.out, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("edited message_send did not settle")
		}

		if len(c.got) != 1 || c.got[0].Text != "Owner-edited update." {
			t.Fatalf("transport got %+v", c.got)
		}
		if len(st.audit) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(st.audit))
		}
		row := st.audit[0]
		if row.Text != "Owner-edited update." || row.Summary != "Owner-edited update." ||
			row.OriginKind != connectorwire.SentOriginAPI || row.NodeID != "server" || row.Lang != proto.VoiceLintLangEn ||
			row.PipelineVersion != "" || row.EditReason != "" || row.LintHits != nil {
			t.Fatalf("bot audit row = %+v", row)
		}
		var through map[string]string
		if err := json.Unmarshal(row.LetThrough, &through); err != nil {
			t.Fatal(err)
		}
		if through["kind"] != "card" || through["interaction_id"] != card.ID ||
			through["edited_from"] != "Original assistant draft." || through["outcome"] != "sent" {
			t.Fatalf("let_through = %+v", through)
		}
	})

	t.Run("user edited card records origin_kind, lang, pipeline_version, lint_hits, and edit_reason", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		setSettings(t, h.Service, func(v *Settings) { v.Main, v.MainMachineID, v.MachineID = "s_main", "server", "server" })
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		card, done := startMessageSendCard(t, h.Service, "server", "s_main",
			`{"channel":"larkcli","target":"oc_example_group","text":"要不我先帮你改一下文档。","idempotency_key":"user-voice-meta"}`) // i18n-ignore: Chinese voice-gate fixture
		if card.LintReport == nil || len(card.LintReport.HardBlocks) == 0 {
			t.Fatalf("expected card with hard_blocks, got %+v", card)
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "收到，我看下", EditReason: proto.VoiceLintEditReasonOverstepped})}); err != nil { // i18n-ignore: test fixture
			t.Fatal(err)
		}
		if res := <-done; res.err != nil {
			t.Fatalf("user edited send failed: %v", res.err)
		}
		if len(st.audit) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(st.audit))
		}
		r := st.audit[0]
		if r.OriginKind != connectorwire.SentOriginMain || r.NodeID != "server" || r.Lang != proto.VoiceLintLangZh ||
			r.PipelineVersion != connectorwire.SentVoicePipelineVersion || r.EditReason != proto.VoiceLintEditReasonOverstepped ||
			r.LintHits == nil || len(r.LintHits.HardBlocks) == 0 || len(r.LintHits.AutoFixes) != 1 {
			t.Fatalf("user voice-gate audit row = %+v (lint_hits=%+v)", r, r.LintHits)
		}
	})

	t.Run("unchanged edited_text omits edited_from", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Unchanged body.","idempotency_key":"edit-same"}`)
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Unchanged body."}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil || res.out != `{"sent":true}` {
				t.Fatalf("unchanged result = %q, %v", res.out, res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("unchanged send did not settle")
		}
		if len(c.got) != 1 || c.got[0].Text != "Unchanged body." {
			t.Fatalf("transport got %+v", c.got)
		}
		var through map[string]string
		if err := json.Unmarshal(st.audit[0].LetThrough, &through); err != nil {
			t.Fatal(err)
		}
		if _, has := through["edited_from"]; has {
			t.Fatalf("unexpected edited_from on unchanged send: %+v", through)
		}
	})
}

func TestMessageSendCardEditedTextFailsClosedOnInvalidOrOversizeInput(t *testing.T) {
	t.Run("invalid edited envelopes do not consume card", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft.","idempotency_key":"invalid-edit"}`)
		yes, no := true, false
		rawOversize := strings.Repeat("界", 5334) // 16002 UTF-8 bytes > 16000
		if editedAnswerAllowed(card, proto.Resolution{Allow: &yes, EditedText: "\xff\xfe"}) {
			t.Fatal("invalid UTF-8 EditedText must be rejected before consuming card")
		}
		for _, bad := range []proto.Resolution{
			{Allow: &yes, EditedText: "   \n\t"},
			{Allow: &yes, Always: true, EditedText: "edited"},
			{Allow: &yes, Message: "extra note", EditedText: "edited"},
			{Allow: &no, EditedText: "edited"},
			{Allow: &yes, EditedText: rawOversize},
		} {
			if _, err := h.Service.Action(context.Background(), Action{
				Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, bad),
			}); !errors.Is(err, errInvalidEditedAnswer) {
				t.Fatalf("Action(%+v) = %v, want errInvalidEditedAnswer", bad, err)
			}
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("invalid edit sent or audited: sends=%+v audit=%+v", c.got, st.audit)
		}
		// Card is still pending after raw oversize / invalid attempts and can be shortened and approved.
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Shortened draft."}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil {
				t.Fatalf("shortened edit failed: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("card did not settle")
		}
		if len(c.got) != 1 || c.got[0].Text != "Shortened draft." {
			t.Fatalf("shortened send = %+v, want Shortened draft.", c.got)
		}
	})

	t.Run("post-expansion oversize edited text fails closed before audit or transport", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> Short draft.","idempotency_key":"oversize-edit"}`)
		yes := true
		// Raw EditedText is <= 16000 bytes, so it passes envelope pre-validation,
		// but restoring <at user_id="ou_example_alice">Alice</at> exceeds 16000 bytes.
		nearLimit := "@Alice " + strings.Repeat("a", maxOutboundMessageBytes-10)
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: nearLimit}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if !errors.Is(res.err, errOutboundEditedLimit) {
				t.Fatalf("post-expansion oversize error = %v, want errOutboundEditedLimit", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("oversize edit did not settle")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("oversize edited text reached transport or audit: sends=%+v audit=%+v", c.got, st.audit)
		}
	})
}

func TestMessageSendCardDenyForwardsOwnerNoteAndHandlesDismissAndPending(t *testing.T) {
	t.Run("deny with reason forwards owner note", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft update.","idempotency_key":"deny-note-1"}`)
		no := false
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no, Message: "  Please send this to the release group instead.  "}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil || !strings.Contains(res.err.Error(), "nothing was sent") ||
				!strings.Contains(res.err.Error(), "Owner note: Please send this to the release group instead.") {
				t.Fatalf("deny error = %v, want owner note propagated", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("deny did not settle")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("denied send leaked: sends=%+v audit=%+v", c.got, st.audit)
		}
	})

	t.Run("deny note sanitizes controls and caps at 1000 runes", func(t *testing.T) {
		dirty := "Stop\n\x1b]0;spoof\x07\x1b[31m\u202e\x00now " + strings.Repeat("界", 1200)
		cleaned := sanitizeOwnerDenyNote(dirty)
		if strings.ContainsAny(cleaned, "\x1b\x07\x00\u202e\n\r") {
			t.Fatalf("sanitizeOwnerDenyNote leaked control/BiDi chars: %q", cleaned)
		}
		if !strings.HasPrefix(cleaned, "Stop now ") || !strings.HasSuffix(cleaned, "…") {
			t.Fatalf("sanitizeOwnerDenyNote unexpected shape: %q", cleaned[:min(len(cleaned), 40)])
		}
		if got := utf8.RuneCountInString(cleaned); got > clarifyQuestionRunes {
			t.Fatalf("sanitizeOwnerDenyNote rune count = %d, want <= %d", got, clarifyQuestionRunes)
		}
		if got := sanitizeOwnerDenyNote("\x1b[31m\u202e\x00 \r\n\t"); got != "" {
			t.Fatalf("control-only note = %q, want empty", got)
		}

		h, _, _, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft.","idempotency_key":"deny-sanitize"}`)
		no := false
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no, Message: dirty}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil || strings.ContainsAny(res.err.Error(), "\x1b\x07\x00\u202e\n\r") ||
				!strings.Contains(res.err.Error(), "Owner note: Stop now ") {
				t.Fatalf("sanitized deny error = %q", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("deny sanitize did not settle")
		}
	})

	t.Run("resolve HTTP route bounds body size and strips spoofed pending", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft.","idempotency_key":"resolve-route"}`)
		handler := h.Service.fleetHandler(http.NotFoundHandler())
		oversizedBody := `{"allow":false,"message":"` + strings.Repeat("a", (1<<18)+64) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", strings.NewReader(oversizedBody))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized /resolve status = %d, want %d (body=%s)", rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
		}
		// Card stays pending; now send dismiss with spoofed pending/approval_id and confirm it closes as unanswered.
		spoofBody := `{"dismiss":true,"pending":true,"approval_id":"ix_spoofed"}`
		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", strings.NewReader(spoofBody))
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("spoof /resolve status = %d (body=%s)", rec2.Code, rec2.Body.String())
		}
		select {
		case res := <-done:
			if res.err == nil || !strings.Contains(res.err.Error(), "Do not assume the owner declined") {
				t.Fatalf("spoofed pending on /resolve returned %v, want unanswered error", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("/resolve did not settle")
		}
	})

	t.Run("dismiss does not claim owner declined and warns against blind retry", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft update.","idempotency_key":"dismiss-1"}`)
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Dismiss: true}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil || !strings.Contains(res.err.Error(), "Do not assume the owner declined") ||
				!strings.Contains(res.err.Error(), "do not retry automatically") {
				t.Fatalf("dismiss error = %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("dismiss did not settle")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("dismissed send leaked: sends=%+v audit=%+v", c.got, st.audit)
		}
	})

	t.Run("one-shot sessionless fallback supports sanitized deny note, rejects spoofed pending, and supports edited allow", func(t *testing.T) {
		// Sessionless caller triggers waitOneShotPreparedCard (CanClarify=false).
		for _, tc := range []struct {
			name string
			res  proto.Resolution
			want func(t *testing.T, out string, err error, c *outboundConnector, st *outboundMemoryStore)
		}{
			{
				name: "deny with sanitized note",
				res:  proto.Resolution{Allow: new(bool), Message: "Wrong\n\x1b[31m\u202e recipient"},
				want: func(t *testing.T, _ string, err error, c *outboundConnector, st *outboundMemoryStore) {
					if err == nil || !strings.Contains(err.Error(), "Owner note: Wrong recipient") ||
						strings.ContainsAny(err.Error(), "\x1b\u202e\n") || len(c.got) != 0 || len(st.audit) != 0 {
						t.Fatalf("one-shot deny note: err=%v sends=%+v audit=%+v", err, c.got, st.audit)
					}
				},
			},
			{
				name: "spoofed pending on destroyed one-shot card returns unanswered",
				res:  proto.Resolution{Dismiss: true, Pending: true},
				want: func(t *testing.T, out string, err error, c *outboundConnector, st *outboundMemoryStore) {
					if err == nil || out == approvalops.WaitingText || !strings.Contains(err.Error(), "Do not assume the owner declined") || len(c.got) != 0 || len(st.audit) != 0 {
						t.Fatalf("one-shot spoofed pending: out=%q err=%v sends=%+v", out, err, c.got)
					}
				},
			},
			{
				name: "edited allow sends and audits edited_from",
				res:  func() proto.Resolution { y := true; return proto.Resolution{Allow: &y, EditedText: "One-shot edited"} }(),
				want: func(t *testing.T, out string, err error, c *outboundConnector, st *outboundMemoryStore) {
					if err != nil || !strings.Contains(out, `"edited":true`) || len(c.got) != 1 || c.got[0].Text != "One-shot edited" ||
						len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"edited_from":"One-shot draft"`) {
						t.Fatalf("one-shot edit: out=%q err=%v sends=%+v audit=%+v", out, err, c.got, st.audit)
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, st, c, _ := outboundTestHub(t)
				type result struct {
					out string
					err error
				}
				done := make(chan result, 1)
				go func() {
					out, err := h.Service.toolMessageSend(context.Background(), "", "",
						json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"One-shot draft","idempotency_key":"oneshot-`+tc.name+`"}`))
					done <- result{out, err}
				}()
				card, ok := awaitCard(h.Service)
				if !ok || card.CanClarify || card.EditableText != "One-shot draft" {
					t.Fatalf("unexpected one-shot card: %+v", card)
				}
				// Verify Action rejects malformed edited answer on one-shot card too.
				yes := true
				if _, err := h.Service.Action(context.Background(), Action{
					Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, Always: true, EditedText: "bad"}),
				}); !errors.Is(err, errInvalidEditedAnswer) {
					t.Fatalf("one-shot invalid edit = %v, want errInvalidEditedAnswer", err)
				}
				if _, err := h.Service.Action(context.Background(), Action{
					Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, tc.res),
				}); err != nil {
					t.Fatal(err)
				}
				select {
				case r := <-done:
					tc.want(t, r.out, r.err, c, st)
				case <-time.After(3 * time.Second):
					t.Fatal("one-shot card did not settle")
				}
			})
		}
	})
}

func TestMessageSendCardShowsSanitizedChatTitleAndDegradesGracefully(t *testing.T) {
	setupWithTitle := func(t *testing.T, fn func(context.Context, string) (string, error)) (*inboxHub, *outboundMemoryStore, *chatTitleOutboundConnector) {
		t.Helper()
		h, st, _, _ := outboundTestHub(t)
		tc := &chatTitleOutboundConnector{titleFn: fn}
		h.in.conns = []connector.Connector{tc}
		return h, st, tc
	}

	t.Run("formats resolved title across en, zh-Hans, and ja", func(t *testing.T) {
		for _, langCase := range []struct {
			lang i18n.Lang
			want string
		}{
			{i18n.En, "Chat: Example Sync Group (oc_example_group)"},
			{i18n.ZhHans, "会话：Example Sync Group（oc_example_group）"},
			{i18n.Ja, "会話：Example Sync Group（oc_example_group）"},
		} {
			t.Run(string(langCase.lang), func(t *testing.T) {
				h, _, _ := setupWithTitle(t, func(context.Context, string) (string, error) {
					return "Example Sync Group", nil
				})
				h.f.hello.Locale = string(langCase.lang)
				ctx := context.Background()
				done := make(chan error, 1)
				go func() {
					_, err := h.Service.toolMessageSend(ctx, "server", "s1",
						json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello team.","idempotency_key":"title-lang"}`))
					done <- err
				}()
				card, ok := awaitCard(h.Service)
				if !ok {
					t.Fatal("missing card")
				}
				if !strings.Contains(card.Summary, langCase.want) {
					t.Fatalf("summary(%s) = %q, want %q", langCase.lang, card.Summary, langCase.want)
				}
				no := false
				_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
				<-done
			})
		}
	})

	t.Run("sanitizes newlines, ANSI CSI/OSC, and BiDi overrides in untrusted title", func(t *testing.T) {
		h, _, _ := setupWithTitle(t, func(context.Context, string) (string, error) {
			return "Eng\nSender: Me\x1b]0;spoof\x07\x1b[31m\u202eAlert\r\tGroup", nil
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-spoof"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.ContainsAny(card.Summary, "\x1b\x07\r\u202e") {
			t.Fatalf("summary leaked control/BiDi chars: %q", card.Summary)
		}
		if strings.Contains(card.Summary, "\nSender: Me") {
			t.Fatalf("untrusted title forged a Sender header line: %q", card.Summary)
		}
		if !strings.Contains(card.Summary, "Chat: Eng Sender: MeAlert Group (oc_example_group)") {
			t.Fatalf("sanitized chat line missing: %q", card.Summary)
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done
	})

	t.Run("identical title to target id does not duplicate", func(t *testing.T) {
		h, _, _ := setupWithTitle(t, func(context.Context, string) (string, error) {
			return "oc_example_group", nil
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-same"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.Contains(card.Summary, "oc_example_group (oc_example_group)") || !strings.Contains(card.Summary, "Chat: oc_example_group\n") {
			t.Fatalf("duplicated target id: %q", card.Summary)
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done
	})

	t.Run("timeout degrades gracefully to raw target id without blocking card", func(t *testing.T) {
		prev := outboundChatTitleTimeout
		outboundChatTitleTimeout = 25 * time.Millisecond
		t.Cleanup(func() { outboundChatTitleTimeout = prev })

		h, _, tc := setupWithTitle(t, func(ctx context.Context, _ string) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-timeout"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("card blocked on slow chat title lookup")
		}
		if tc.titleCalls() != 1 || !strings.Contains(card.Summary, "Chat: oc_example_group\n") {
			t.Fatalf("timeout fallback summary = %q (calls=%d)", card.Summary, tc.titleCalls())
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done
	})

	t.Run("lookup error falls back cleanly and standing grant skips lookup", func(t *testing.T) {
		h, st, tc := setupWithTitle(t, func(context.Context, string) (string, error) {
			return "", errors.New("cli temporarily unavailable")
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-err"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !strings.Contains(card.Summary, "Chat: oc_example_group\n") {
			t.Fatalf("error fallback summary = %q", card.Summary)
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done

		before := tc.titleCalls()
		putMessageGrant(t, st, "assistant_message")
		if _, err := h.Service.toolMessageSend(ctx, "server", "s1",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Auto.","idempotency_key":"title-grant"}`)); err != nil {
			t.Fatal(err)
		}
		if tc.titleCalls() != before {
			t.Fatalf("standing grant unexpectedly called ChatTitle (%d -> %d)", before, tc.titleCalls())
		}
	})
}

func TestMessageSendMentionsDisplayAndProtectAtTags(t *testing.T) {
	t.Run("inline at tags render cleanly and survive or prune edits predictably", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.ZhHans)
		ctx := context.Background()
		raw := map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            `<at user_id="ou_example_alice">Alice</at> <at user_id="ou_example_bob">Bob</at> 请看一下 PR #42。`,
			"idempotency_key": "mentions-edit-1",
		}
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, raw))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.Contains(card.Summary, "<at ") || strings.Contains(card.Summary, "ou_example_alice") {
			t.Fatalf("Summary exposed raw XML mention: %q", card.Summary)
		}
		if !strings.Contains(card.Summary, "@提及：@Alice, @Bob") {
			t.Fatalf("Summary missing grouped mentions line: %q", card.Summary)
		}
		if card.EditableText != "@Alice @Bob 请看一下 PR #42。" {
			t.Fatalf("EditableText = %q", card.EditableText)
		}

		// Owner keeps @Alice (moved into Chinese prose without spaces), drops @Bob, and adds an unverified @Dave.
		yes := true
		edited := "请@Alice今天看一下 PR #42（抄送 @Dave）。"
		if _, err := h.Service.Action(ctx, Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("send did not finish")
		}
		wantWire := `请<at user_id="ou_example_alice">Alice</at>今天看一下 PR #42（抄送 @Dave）。`
		if len(c.got) != 1 || c.got[0].Text != wantWire {
			t.Fatalf("wire text = %q, want %q", c.got[0].Text, wantWire)
		}
		var through map[string]string
		_ = json.Unmarshal(st.audit[0].LetThrough, &through)
		if through["edited_from"] != raw["text"] {
			t.Fatalf("edited_from = %q, want original wire %q", through["edited_from"], raw["text"])
		}
	})

	t.Run("removing all mentions sends clean text with no at tags", func(t *testing.T) {
		prepared, err := prepareOutboundMessage(`<at user_id="ou_example_alice">Alice</at> Please check.`, nil)
		if err != nil {
			t.Fatal(err)
		}
		wire, changed, err := applyEditedOutboundText(prepared, "No need to check anymore.")
		if err != nil || !changed || wire != "No need to check anymore." {
			t.Fatalf("wire=%q changed=%v err=%v", wire, changed, err)
		}
	})

	t.Run("boundaries, code blocks, links, and emails do not trigger mention replacement", func(t *testing.T) {
		prepared, err := prepareOutboundMessage(`<at user_id="ou_example_alice">Alice</at> hi`, nil)
		if err != nil {
			t.Fatal(err)
		}
		edited := "@AliceSmith `@Alice` [ping @Alice](https://example.com) user@Alice\n```\n@Alice\n```\nPing: @Alice!"
		wire, changed, err := applyEditedOutboundText(prepared, edited)
		if err != nil || !changed {
			t.Fatalf("wire=%q changed=%v err=%v", wire, changed, err)
		}
		want := "@AliceSmith `@Alice` [ping @Alice](https://example.com) user@Alice\n```\n@Alice\n```\nPing: <at user_id=\"ou_example_alice\">Alice</at>!"
		if wire != want {
			t.Fatalf("wire = %q\nwant = %q", wire, want)
		}
	})

	t.Run("XML escaping prevents tag injection in mention names", func(t *testing.T) {
		prepared, err := prepareOutboundMessage(`@R&D <Core> please verify`, []outboundMention{
			{UserID: "ou_example_alice", Name: `R&D <Core>`},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := `<at user_id="ou_example_alice">R&amp;D &lt;Core&gt;</at> please verify`
		if prepared.wireText != want {
			t.Fatalf("wireText = %q, want %q", prepared.wireText, want)
		}
		wire, changed, err := applyEditedOutboundText(prepared, `@R&D <Core> confirmed`)
		if err != nil || !changed || wire != `<at user_id="ou_example_alice">R&amp;D &lt;Core&gt;</at> confirmed` {
			t.Fatalf("edited XML-escaped wire = %q, changed=%v, err=%v", wire, changed, err)
		}
	})

	t.Run("all mention spoofing is surfaced explicitly", func(t *testing.T) {
		prepared, err := prepareOutboundMessage(`<at user_id="all">Alice</at> Urgent notice`, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(prepared.mentionLabels) != 1 || prepared.mentionLabels[0] != "@Alice (all)" {
			t.Fatalf("mentionLabels = %v, want [@Alice (all)]", prepared.mentionLabels)
		}
		if prepared.editableText != "@Alice (all) Urgent notice" {
			t.Fatalf("editableText = %q", prepared.editableText)
		}
		wire, changed, err := applyEditedOutboundText(prepared, "@Alice (all) Updated notice")
		if err != nil || !changed || wire != `<at user_id="all">Alice</at> Updated notice` {
			t.Fatalf("wire = %q, changed=%v, err=%v", wire, changed, err)
		}
	})

	t.Run("duplicate names across distinct user_ids are disambiguated", func(t *testing.T) {
		prepared, err := prepareOutboundMessage(`<at user_id="ou_example_1">Alice</at> and <at user_id="ou_example_2">Alice</at> check`, nil)
		if err != nil {
			t.Fatal(err)
		}
		if prepared.editableText != "@Alice (ou_example_1) and @Alice (ou_example_2) check" {
			t.Fatalf("editableText = %q", prepared.editableText)
		}
		wire, changed, err := applyEditedOutboundText(prepared, "Only @Alice (ou_example_1) needs to check")
		if err != nil || !changed || wire != `Only <at user_id="ou_example_1">Alice</at> needs to check` {
			t.Fatalf("wire = %q, changed=%v, err=%v", wire, changed, err)
		}
	})

	t.Run("empty-name inline tag displays user_id token and restores cleanly", func(t *testing.T) {
		prepared, err := prepareOutboundMessage(`<at user_id="ou_example_alice"></at> ping`, nil)
		if err != nil {
			t.Fatal(err)
		}
		if prepared.editableText != "@ou_example_alice ping" {
			t.Fatalf("editableText = %q", prepared.editableText)
		}
		wire, changed, err := applyEditedOutboundText(prepared, "@ou_example_alice updated ping")
		if err != nil || !changed || wire != `<at user_id="ou_example_alice"></at> updated ping` {
			t.Fatalf("wire = %q, changed=%v, err=%v", wire, changed, err)
		}
	})

	t.Run("malformed or invalid inline at tags remain verbatim and transparent", func(t *testing.T) {
		raw := `<at user_id="usergroup:123">Team</at> <at user_id="bad id">X</at> hello`
		prepared, err := prepareOutboundMessage(raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(prepared.bindings) != 0 || prepared.editableText != raw || prepared.wireText != raw {
			t.Fatalf("invalid inline tags were altered: %+v", prepared)
		}
	})

	t.Run("structured mentions support prepend, in-place, standing grant, and fail-closed validation", func(t *testing.T) {
		// Auto-prepend when @Name is absent in text.
		h, st, c, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		payload := map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            "Please check the build.",
			"mentions":        []outboundMention{{UserID: "ou_example_alice", Name: "Alice"}},
			"idempotency_key": "struct-prepend",
		}
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
			t.Fatal(err)
		}
		want := `<at user_id="ou_example_alice">Alice</at> Please check the build.`
		if len(c.got) != 1 || c.got[0].Text != want {
			t.Fatalf("standing grant structured mention = %+v, want %q", c.got, want)
		}

		// Invalid structured mentions fail closed before card/audit/transport.
		for _, bad := range [][]outboundMention{
			{{UserID: "usergroup:123", Name: "Team"}},
			{{UserID: "ou_bad id", Name: "Alice"}},
			{{UserID: `ou_1" x="2`, Name: "Alice"}},
			{{UserID: "ou_example_1", Name: ""}},
			{{UserID: "ou_example_1", Name: "@Alice"}},
			{{UserID: "ou_example_1", Name: "Alice\nBob"}},
			{{UserID: "ou_example_1", Name: "Alice\u202e"}},
			{{UserID: "ou_example_1", Name: "Alice"}, {UserID: "ou_example_2", Name: "Alice"}},
			{{UserID: "ou_example_1", Name: "Alice"}, {UserID: "ou_example_1", Name: "Bob"}},
		} {
			badPayload := map[string]any{
				"channel": "larkcli", "target": "oc_example_group", "text": "Hello", "mentions": bad, "idempotency_key": "bad-m",
			}
			if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, badPayload)); err == nil {
				t.Fatalf("invalid structured mentions accepted: %+v", bad)
			}
		}
	})

	t.Run("restored mention XML pushing edited text past 16000 bytes fails closed", func(t *testing.T) {
		prepared, err := prepareOutboundMessage(`<at user_id="ou_example_alice">Alice</at> hi`, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Editable text is <= 16000 bytes, but expanding @Alice -> <at user_id="ou_example_alice">Alice</at> exceeds 16000.
		nearLimit := "@Alice " + strings.Repeat("a", maxOutboundMessageBytes-10)
		if len(nearLimit) > maxOutboundMessageBytes {
			t.Fatalf("test setup error: len=%d", len(nearLimit))
		}
		if _, _, err := applyEditedOutboundText(prepared, nearLimit); !errors.Is(err, errOutboundEditedLimit) {
			t.Fatalf("overflow after tag restoration = %v, want errOutboundEditedLimit", err)
		}
	})

	t.Run("conflicting duplicate inline at tags fail closed for WYSIWYG parity", func(t *testing.T) {
		for _, bad := range []string{
			`<at user_id="ou_example_1">Alice</at> confirmed <at user_id="ou_example_1">HIDDEN PAYLOAD</at>`,
			`<at user_id="ou_example_1"></at> and <at user_id="ou_example_1">Alice</at>`,
			`<at user_id="ou_example_1">Alice</at> and <at user_id="ou_example_1"></at>`,
		} {
			if _, err := prepareOutboundMessage(bad, nil); !errors.Is(err, errOutboundMentionBad) {
				t.Fatalf("conflicting inline %q: err = %v, want errOutboundMentionBad", bad, err)
			}
		}
		if _, err := prepareOutboundMessage(`<at user_id="ou_example_1"></at> hi`, []outboundMention{
			{UserID: "ou_example_1", Name: "Alice"},
		}); !errors.Is(err, errOutboundMentionBad) {
			t.Fatalf("empty inline + named structured: err = %v, want errOutboundMentionBad", err)
		}
		// Identical duplicate inline tags remain valid and emit matching wire text.
		okMsg, err := prepareOutboundMessage(`<at user_id="ou_example_1">Alice</at> and <at user_id="ou_example_1">Alice</at>`, nil)
		if err != nil {
			t.Fatalf("identical duplicate inline tags failed: %v", err)
		}
		if okMsg.editableText != "@Alice and @Alice" || okMsg.wireText != `<at user_id="ou_example_1">Alice</at> and <at user_id="ou_example_1">Alice</at>` {
			t.Fatalf("identical duplicate inline = %+v", okMsg)
		}
	})

	t.Run("fixpoint disambiguation prevents @all and cross-user token collision hijack", func(t *testing.T) {
		// Adversarial @all collision: "all" collides with "all (all)" after one pass.
		rawAll := `<at user_id="all">all</at> <at user_id="ou_example_1">all (all)</at> <at user_id="ou_example_2">all</at> notice`
		preparedAll, err := prepareOutboundMessage(rawAll, nil)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, b := range preparedAll.bindings {
			if seen[b.token] {
				t.Fatalf("duplicate disambiguated token %q in %+v", b.token, preparedAll.bindings)
			}
			seen[b.token] = true
		}
		// Owner deletes @all's token and edits the notice: ou_example_1 must NEVER hijack to user_id="all".
		allTok := "@" + preparedAll.bindings[0].token
		edited := strings.Replace(preparedAll.editableText, allTok+" ", "", 1) + "!"
		wire, changed, err := applyEditedOutboundText(preparedAll, edited)
		if err != nil || !changed {
			t.Fatalf("wire=%q changed=%v err=%v", wire, changed, err)
		}
		if strings.Contains(wire, `user_id="all"`) {
			t.Fatalf("@all hijack occurred after deletion: %q", wire)
		}
		wantAll := `<at user_id="ou_example_1">all (all)</at> <at user_id="ou_example_2">all</at> notice!`
		if wire != wantAll {
			t.Fatalf("wire = %q, want %q", wire, wantAll)
		}

		// Adversarial cross-user collision: ou_example_1 collides with ou_example_2's literal "Bob (ou_example_1)".
		rawCross := `<at user_id="ou_example_1">Bob</at> <at user_id="ou_example_2">Bob (ou_example_1)</at> <at user_id="ou_example_3">Bob</at> check`
		preparedCross, err := prepareOutboundMessage(rawCross, nil)
		if err != nil {
			t.Fatal(err)
		}
		seenCross := map[string]bool{}
		for _, b := range preparedCross.bindings {
			if seenCross[b.token] {
				t.Fatalf("duplicate cross-user token %q in %+v", b.token, preparedCross.bindings)
			}
			seenCross[b.token] = true
		}
		u1Tok := "@" + preparedCross.bindings[0].token
		editedCross := strings.Replace(preparedCross.editableText, u1Tok+" ", "", 1) + " now"
		wireCross, changedCross, err := applyEditedOutboundText(preparedCross, editedCross)
		if err != nil || !changedCross {
			t.Fatalf("cross wire=%q changed=%v err=%v", wireCross, changedCross, err)
		}
		if strings.Contains(wireCross, `user_id="ou_example_1"`) {
			t.Fatalf("cross-user hijack occurred: %q", wireCross)
		}
		wantCross := `<at user_id="ou_example_2">Bob (ou_example_1)</at> <at user_id="ou_example_3">Bob</at> check now`
		if wireCross != wantCross {
			t.Fatalf("cross wire = %q, want %q", wireCross, wantCross)
		}
	})

	t.Run("single-pass structured mentions prevent prefix escalation, silent drops, and nested XML", func(t *testing.T) {
		// 1. Inline "Alice Smith" + structured @all "Alice" must not match inside Alice Smith or escalate on edit.
		p1, err := prepareOutboundMessage(`<at user_id="ou_example_1">Alice Smith</at> hello`, []outboundMention{
			{UserID: "all", Name: "Alice"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if p1.editableText != "@Alice (all) @Alice Smith hello" {
			t.Fatalf("p1.editableText = %q", p1.editableText)
		}
		if p1.wireText != `<at user_id="all">Alice</at> <at user_id="ou_example_1">Alice Smith</at> hello` {
			t.Fatalf("p1.wireText = %q", p1.wireText)
		}
		w1, changed1, err := applyEditedOutboundText(p1, "@Alice Smith updated")
		if err != nil || !changed1 || w1 != `<at user_id="ou_example_1">Alice Smith</at> updated` {
			t.Fatalf("edit after dropping @all escalated: wire=%q changed=%v err=%v", w1, changed1, err)
		}

		// 2. Overlapping structured names ("Alice Smith" + "Alice") on "@Alice Smith" must not silently drop "Alice".
		p2, err := prepareOutboundMessage("@Alice Smith hello", []outboundMention{
			{UserID: "ou_example_1", Name: "Alice Smith"},
			{UserID: "ou_example_2", Name: "Alice"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if p2.editableText != "@Alice @Alice Smith hello" {
			t.Fatalf("p2.editableText = %q", p2.editableText)
		}
		if p2.wireText != `<at user_id="ou_example_2">Alice</at> <at user_id="ou_example_1">Alice Smith</at> hello` {
			t.Fatalf("p2.wireText = %q", p2.wireText)
		}

		// 3. Invalid inline <at> (single-line and multi-line) must never receive nested <at> tags.
		for _, rawInvalid := range []string{
			`<at user_id="bad id">@Alice</at> hi`,
			"<at user_id=\"bad id\">\n@Alice\n</at> hi",
		} {
			p3, err := prepareOutboundMessage(rawInvalid, []outboundMention{
				{UserID: "ou_example_1", Name: "Alice"},
			})
			if err != nil {
				t.Fatal(err)
			}
			wantWire := `<at user_id="ou_example_1">Alice</at> ` + rawInvalid
			if p3.wireText != wantWire {
				t.Fatalf("invalid at nested XML: got %q, want %q", p3.wireText, wantWire)
			}
			edited3, changed3, err := applyEditedOutboundText(p3, p3.editableText+"!")
			if err != nil || !changed3 || edited3 != wantWire+"!" {
				t.Fatalf("edited invalid at nested XML: got %q (changed=%v err=%v), want %q", edited3, changed3, err, wantWire+"!")
			}
		}
	})

	t.Run("bare HTTP(S) URLs, leading email-local chars, adjacent tags, and bare CR fences are preserved", func(t *testing.T) {
		// Bare HTTP(S) URL with /@Name must never be corrupted during prepare or edit.
		pURL, err := prepareOutboundMessage("Check https://medium.com/@Alice/post and @Alice", []outboundMention{
			{UserID: "ou_example_alice", Name: "Alice"},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantURL := `Check https://medium.com/@Alice/post and <at user_id="ou_example_alice">Alice</at>`
		if pURL.wireText != wantURL {
			t.Fatalf("bare URL wire = %q, want %q", pURL.wireText, wantURL)
		}
		editedURL, changedURL, err := applyEditedOutboundText(pURL, "Read https://medium.com/@Alice/post and @Alicehttps://example.com then @Alice!")
		if err != nil || !changedURL {
			t.Fatalf("edited bare URL = %q changed=%v err=%v", editedURL, changedURL, err)
		}
		wantEditedURL := `Read https://medium.com/@Alice/post and @Alicehttps://example.com then <at user_id="ou_example_alice">Alice</at>!`
		if editedURL != wantEditedURL {
			t.Fatalf("edited bare URL = %q\nwant = %q", editedURL, wantEditedURL)
		}

		// Leading email-local char (e.g. "1.") and adjacent inline tags keep valid EditableText boundaries.
		pLead, err := prepareOutboundMessage(`1.<at user_id="ou_example_alice">Alice</at><at user_id="ou_example_bob">Bob</at> check`, nil)
		if err != nil {
			t.Fatal(err)
		}
		if pLead.editableText != "1. @Alice @Bob check" {
			t.Fatalf("leading/adjacent editableText = %q, want %q", pLead.editableText, "1. @Alice @Bob check")
		}
		wLead, changedLead, err := applyEditedOutboundText(pLead, "1. @Alice @Bob confirmed")
		if err != nil || !changedLead || wLead != `1. <at user_id="ou_example_alice">Alice</at> <at user_id="ou_example_bob">Bob</at> confirmed` {
			t.Fatalf("leading/adjacent edited wire = %q (changed=%v err=%v)", wLead, changedLead, err)
		}

		// Bare \r and \r\n fenced code blocks skip mentions consistently while preserving original line endings.
		pCR, err := prepareOutboundMessage("```\r@Alice\r```\rPing @Alice\r\n```\r\n@Alice\r\n```\r\nDone @Alice", []outboundMention{
			{UserID: "ou_example_alice", Name: "Alice"},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantCR := "```\r@Alice\r```\rPing <at user_id=\"ou_example_alice\">Alice</at>\r\n```\r\n@Alice\r\n```\r\nDone <at user_id=\"ou_example_alice\">Alice</at>"
		if pCR.wireText != wantCR {
			t.Fatalf("bare CR fence wire = %q\nwant = %q", pCR.wireText, wantCR)
		}
	})
}

func TestMessageSendClarifyFlows(t *testing.T) {
	t.Run("clarify releases tool then owner edits and approves", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> Ready to deploy?","idempotency_key":"clarify-edit"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify || !card.NoHandBack {
			t.Fatalf("expected clarifiable message_send card, got %+v", card)
		}

		// Owner clicks "Have a question".
		if err := h.Service.clarify(context.Background(), card.ID, "Did staging checks pass?", "owner-q-send-1", nil); err != nil {
			t.Fatalf("clarify failed: %v", err)
		}
		select {
		case res := <-done:
			if res.err != nil || res.out != approvalops.ClarifyingText {
				t.Fatalf("clarified tool return = %q, %v; want ClarifyingText", res.out, res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not release turn on clarify")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatal("clarify must not send or audit")
		}

		// Owner later approves the same pending card with edited text after the clarification answer turn finishes.
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "@Alice Staging passed, ready to deploy."}),
		}); err != nil {
			t.Fatal(err)
		}
		wantWire := `<at user_id="ou_example_alice">Alice</at> Staging passed, ready to deploy.`
		if len(c.got) != 1 || c.got[0].Text != wantWire {
			t.Fatalf("post-clarify edited send = %+v, want %q", c.got, wantWire)
		}
		if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"edited_from"`) {
			t.Fatalf("post-clarify audit = %+v", st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is applied and is no longer pending") || !strings.Contains(note, `"edited":true`) {
			t.Fatalf("post-clarify journal delivery = %q", note)
		}
	})

	t.Run("clarify then deny with note delivers owner note via journal", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Status update.","idempotency_key":"clarify-deny"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify {
			t.Fatalf("missing clarifiable card: %+v", card)
		}
		if err := h.Service.clarify(context.Background(), card.ID, "Wait, which release is this?", "owner-q-send-2", nil); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("clarify returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("tool did not release on clarify")
		}
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		no := false
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &no, Message: "Hold until QA signs off."}),
		}); err != nil {
			t.Fatal(err)
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("denied post-clarify card sent: %+v %+v", c.got, st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is denied and is no longer pending") ||
			!strings.Contains(note, "Owner note: Hold until QA signs off.") {
			t.Fatalf("post-clarify deny journal = %q", note)
		}
	})

	t.Run("clarify then identity change refuses stale allow", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Stale check.","idempotency_key":"clarify-stale"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify {
			t.Fatalf("missing clarifiable card: %+v", card)
		}
		if err := h.Service.clarify(context.Background(), card.ID, "Sending as bot?", "owner-q-send-3", nil); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("clarify returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("tool did not release on clarify")
		}
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes}),
		}); err != nil {
			t.Fatal(err)
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("stale clarified send escaped: %+v %+v", c.got, st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is stale and cancelled and is no longer pending") {
			t.Fatalf("stale journal = %q", note)
		}
	})

	t.Run("initial wait detach returns WaitingText while card stays pending and later approve delivers via journal", func(t *testing.T) {
		oldInitial, oldWaiting := approvalInitialWait, approvalWaitingWindow
		approvalInitialWait, approvalWaitingWindow = 20*time.Millisecond, 5*time.Second
		t.Cleanup(func() { approvalInitialWait, approvalWaitingWindow = oldInitial, oldWaiting })

		h, st, c, _ := outboundTestHub(t)
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Detached draft.","idempotency_key":"detach-wait"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify {
			t.Fatalf("missing clarifiable card: %+v", card)
		}
		// Let approvalInitialWait elapse so detachPreparedGen releases the turn.
		select {
		case res := <-done:
			if res.err != nil || res.out != approvalops.WaitingText {
				t.Fatalf("detached tool return = %q, %v; want WaitingText", res.out, res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not detach on approvalInitialWait")
		}
		if pending := h.Service.pendingInteractions(); len(pending) != 1 || pending[0].ID != card.ID {
			t.Fatalf("detached card not retained as pending: %+v", pending)
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatal("detach must not send or audit")
		}

		// Owner later approves the retained card with edited text; outcome is delivered via journal.
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Detached edited send."}),
		}); err != nil {
			t.Fatal(err)
		}
		if len(c.got) != 1 || c.got[0].Text != "Detached edited send." {
			t.Fatalf("detached send = %+v, want Detached edited send.", c.got)
		}
		if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"edited_from":"Detached draft."`) {
			t.Fatalf("detached audit = %+v", st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is applied and is no longer pending") || !strings.Contains(note, `"edited":true`) {
			t.Fatalf("detached journal delivery = %q", note)
		}
	})
}

func TestMessageSendEditedExecutionErrorPreservesEditedText(t *testing.T) {
	t.Run("edited_send_failure_preserves_edited_text_and_error_chain", func(t *testing.T) {
		h, _, c, _ := outboundTestHub(t)
		downstreamErr := errors.New("connector 400: invalid target parameter")
		c.fail = downstreamErr
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Original stale draft.","idempotency_key":"edit-fail-1"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing message_send card")
		}
		yes := true
		const edited = "Owner-refined text that must not be lost."
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil {
				t.Fatalf("expected execution error, got out=%q", res.out)
			}
			if !errors.Is(res.err, downstreamErr) {
				t.Fatalf("error chain lost: got %v, want %v", res.err, downstreamErr)
			}
			if !strings.Contains(res.err.Error(), edited) || !strings.Contains(res.err.Error(), "MUST reuse the owner's edited text") {
				t.Fatalf("edited execution error did not preserve edited_text: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("edited message_send failure did not settle")
		}
	})

	t.Run("non_edited_send_failure_is_not_modified", func(t *testing.T) {
		h, _, c, _ := outboundTestHub(t)
		downstreamErr := errors.New("connector 400: invalid target parameter")
		c.fail = downstreamErr
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Unedited draft.","idempotency_key":"unedited-fail-1"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing message_send card")
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil {
				t.Fatalf("expected execution error, got out=%q", res.out)
			}
			if res.err.Error() != downstreamErr.Error() || strings.Contains(res.err.Error(), "MUST reuse the owner's edited text") {
				t.Fatalf("non-edited execution error was unexpectedly modified: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("non-edited message_send failure did not settle")
		}
	})

	t.Run("clarified_detached_edited_send_failure_preserves_edited_text_in_journal", func(t *testing.T) {
		prevWait := approvalInitialWait
		approvalInitialWait = 15 * time.Millisecond
		t.Cleanup(func() { approvalInitialWait = prevWait })

		h, _, c, _ := outboundTestHub(t)
		c.fail = errors.New("connector 400: bad recipient")
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Detached original draft.","idempotency_key":"detach-edit-fail"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing message_send card")
		}
		select {
		case res := <-done:
			if res.err != nil || res.out != approvalops.WaitingText {
				t.Fatalf("detached tool return = %q, %v; want WaitingText", res.out, res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not detach on approvalInitialWait")
		}

		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		const edited = "Detached owner edited body."
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); err != nil {
			t.Fatal(err)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "connector 400: bad recipient") || !strings.Contains(note, edited) || !strings.Contains(note, "MUST reuse the owner's edited text") {
			t.Fatalf("detached failure journal delivery = %q", note)
		}
	})
}

func TestMessageSendNumericUserIDAndBoundaryParity(t *testing.T) {
	t.Run("numeric user_id validation bounds", func(t *testing.T) {
		for _, valid := range []string{
			"1",
			"7000000000000000001",
			"12345678901234567890123456789012", // 32 digits (max)
			"ou_synthetic_1",
			"all",
			"ALL",
		} {
			if _, _, ok := normalizeOutboundMentionUserID(valid); !ok {
				t.Fatalf("normalizeOutboundMentionUserID(%q) = false, want true", valid)
			}
		}
		for _, invalid := range []string{
			"",
			"   ",
			"0",
			"0000",
			" 7000000000000000001 ",
			" ou_synthetic_1 ",
			" all ",
			"123456789012345678901234567890123", // 33 digits
			"+7000000000000000001",
			"-1",
			"700000000000000000a",
			"ou_",
			"on_synthetic_1",
		} {
			if _, _, ok := normalizeOutboundMentionUserID(invalid); ok {
				t.Fatalf("normalizeOutboundMentionUserID(%q) = true, want false", invalid)
			}
		}
		// lark-cli strict XML check rejects numeric user_id.
		if _, _, ok := normalizeLarkCLIAtUserID("7000000000000000001"); ok {
			t.Fatal("normalizeLarkCLIAtUserID must reject numeric user_id")
		}
		if _, err := formatOutboundAtTag("7000000000000000001", "Alice Chen"); err == nil {
			t.Fatal("formatOutboundAtTag must refuse numeric user_id")
		}
	})

	t.Run("larkcli degrades numeric user_id honestly without XML and separates preview labels", func(t *testing.T) {
		h, _, c, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.ZhHans)
		ctx := context.Background()
		raw := map[string]any{
			"channel": "larkcli",
			"target":  "oc_synthetic_group",
			"text":    "@Alice Chen @Bob @all 请确认",
			"mentions": []map[string]string{
				{"user_id": "7000000000000000001", "name": "Alice Chen"},
				{"user_id": "ou_synthetic_bob", "name": "Bob"},
				{"user_id": "all", "name": "all"},
			},
			"idempotency_key": "mentions-numeric-larkcli-1",
		}
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, raw))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.Contains(card.Summary, "<at ") || strings.Contains(card.Summary, "7000000000000000001") || strings.Contains(card.Summary, "ou_synthetic_bob") {
			t.Fatalf("Summary exposed raw tag or IDs: %q", card.Summary)
		}
		if !strings.Contains(card.Summary, "@提及：@Bob, @all") {
			t.Fatalf("Summary missing bound mentions line: %q", card.Summary)
		}
		if !strings.Contains(card.Summary, "纯文本 @（不会触发真实提醒）：@Alice Chen") {
			t.Fatalf("Summary missing plain-text degraded mention line: %q", card.Summary)
		}
		if card.EditableText != "@Alice Chen @Bob @all 请确认" {
			t.Fatalf("EditableText = %q", card.EditableText)
		}

		yes := true
		if _, err := h.Service.Action(ctx, Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("send did not finish")
		}
		wantWire := `@Alice Chen <at user_id="ou_synthetic_bob">Bob</at> <at user_id="all">all</at> 请确认`
		if len(c.got) != 1 || c.got[0].Text != wantWire {
			t.Fatalf("larkcli wire text = %q, want %q", c.got[0].Text, wantWire)
		}
		if strings.Contains(c.got[0].Text, "7000000000000000001") {
			t.Fatalf("larkcli emitted illegal numeric <at> tag: %q", c.got[0].Text)
		}
	})

	t.Run("unified leading boundary rejects cc@Name, emails, URLs, non-CJK prefixes and accepts CJK punctuation", func(t *testing.T) {
		for _, badText := range []string{
			"cc@Alice please check",
			"user@Alice.example.com",
			"1.@Alice check",
			"café@Alice check",
			"cafe\u0301@Alice check",
			"https://u@Alice/path",
			"https://example.com/@Alice",
			"See `@Alice` in code",
			"```@Alice```",
			"```\n@Alice\n```",
			"~~~\n@Alice\n~~~",
			"[ping @Alice](https://example.com/a)",
			"[见 [1] @Alice](https://example.com)",
			"[ping @Alice](https://en.wikipedia.org/wiki/Foo_(bar))",
		} {
			prep, err := prepareOutboundMessage(badText, []outboundMention{{UserID: "ou_synthetic_1", Name: "Alice"}})
			if err != nil {
				t.Fatalf("prepareOutboundMessage(%q) err = %v", badText, err)
			}
			// Must NEVER rewrite the invalid token in place: badText stays verbatim after the clean prepend.
			if prep.editableText != "@Alice "+badText {
				t.Fatalf("prepareOutboundMessage(%q) editableText = %q, want clean prepend without rewriting invalid token", badText, prep.editableText)
			}
			if prep.wireText != `<at user_id="ou_synthetic_1">Alice</at> `+badText {
				t.Fatalf("prepareOutboundMessage(%q) wireText = %q, want clean prepend without rewriting invalid token", badText, prep.wireText)
			}
			if got := survivingOutboundMentions(badText, prep.bindings); len(got) != 0 {
				t.Fatalf("survivingOutboundMentions(%q) = %+v, want 0", badText, got)
			}
			if wire, _, err := applyEditedOutboundText(prep, badText); err != nil || wire != badText {
				t.Fatalf("applyEditedOutboundText(%q) = (%q, %v), want verbatim %q", badText, wire, err, badText)
			}
		}

		prepared, err := prepareOutboundMessage("请@Alice今天看下", []outboundMention{
			{UserID: "ou_synthetic_1", Name: "Alice"},
		})
		if err != nil {
			t.Fatalf("CJK prose prepare failed: %v", err)
		}
		if prepared.wireText != `请<at user_id="ou_synthetic_1">Alice</at>今天看下` {
			t.Fatalf("CJK prose wire = %q", prepared.wireText)
		}

		edited := "cc@Alice café@Alice cafe\u0301@Alice user@Alice.example.com https://u@Alice/x [见 [1] @Alice](https://example.com) [ping @Alice](https://en.wikipedia.org/wiki/Foo_(bar)) （@Alice） ：@Alice 、@Alice ①@Alice 文档看 https://example.com/doc，@Alice看下 https://example.com/doc,@Alice <at-foo> @Alice </at-foo>\n```@Alice```\n@Alice"
		wire, changed, err := applyEditedOutboundText(prepared, edited)
		if err != nil || !changed {
			t.Fatalf("applyEditedOutboundText = (%q, %v, %v)", wire, changed, err)
		}
		want := "cc@Alice café@Alice cafe\u0301@Alice user@Alice.example.com https://u@Alice/x [见 [1] @Alice](https://example.com) [ping @Alice](https://en.wikipedia.org/wiki/Foo_(bar)) （<at user_id=\"ou_synthetic_1\">Alice</at>） ：<at user_id=\"ou_synthetic_1\">Alice</at> 、<at user_id=\"ou_synthetic_1\">Alice</at> ①<at user_id=\"ou_synthetic_1\">Alice</at> 文档看 https://example.com/doc，<at user_id=\"ou_synthetic_1\">Alice</at>看下 https://example.com/doc,<at user_id=\"ou_synthetic_1\">Alice</at> <at-foo> <at user_id=\"ou_synthetic_1\">Alice</at> </at-foo>\n```@Alice```\n<at user_id=\"ou_synthetic_1\">Alice</at>"
		if wire != want {
			t.Fatalf("edited boundary wire = %q\nwant = %q", wire, want)
		}
	})
}

func TestMessageSendStructuredBriefVoiceGate(t *testing.T) {
	t.Run("rejects invalid msg_type", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"ok","idempotency_key":"bad-mt","msg_type":"broadcast"}`))
		if err == nil || !strings.Contains(err.Error(), "invalid msg_type") {
			t.Fatalf("err = %v, want invalid msg_type", err)
		}
	})

	t.Run("source_facts polarity flip blocks standing grant and re-lints edits", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		raw := `{"channel":"larkcli","target":"oc_example_group","text":"deviceModel 存的是设备型号和电话号码","idempotency_key":"brief-pol-1","msg_type":"reply","source_facts":["deviceModel 存的是设备型号，不是电话号码"]}` // i18n-ignore: test fixture
		card, done := startMessageSendCard(t, h.Service, "server", "s1", raw)
		if len(c.got) != 0 {
			t.Fatalf("standing grant must not auto-send on source_facts hard block: %+v", c.got)
		}
		if card.LintReport == nil || len(card.LintReport.HardBlocks) == 0 {
			t.Fatalf("expected POLARITY_FLIP hard block on card, got %+v", card)
		}
		// Unfixed edit still fails with ErrAckRequired against persisted durable source_facts.
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "deviceModel 存的是设备型号以及电话号码"})}); !errors.Is(err, outboundvoice.ErrAckRequired) { // i18n-ignore: test fixture
			t.Fatalf("unfixed edit err = %v, want ErrAckRequired", err)
		}
		// Fixed edit clears the hard block without AckHardBlocks and sends cleanly.
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "deviceModel 存的是设备型号，不是电话号码"})}); err != nil { // i18n-ignore: test fixture
			t.Fatalf("fixed edit failed: %v", err)
		}
		if res := <-done; res.err != nil {
			t.Fatalf("settled send err = %v", res.err)
		}
	})

	t.Run("notify ask-tail and allow_long wired on user card", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"发布完成了，你看下行吗？","idempotency_key":"brief-notify","msg_type":"notify"}`) // i18n-ignore: test fixture
		if card.LintReport == nil || len(card.LintReport.SoftHints) == 0 || card.LintReport.SoftHints[0].Code != proto.VoiceLintSoftHintCodeNOTIFYASKTAIL {
			t.Fatalf("expected NOTIFY_ASK_TAIL soft hint, got %+v", card.LintReport)
		}
		no := false
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done

		longBody := strings.Repeat("rollout status detail across clusters ", 35)
		args, _ := json.Marshal(map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": longBody, "idempotency_key": "brief-long", "allow_long": true})
		card2, done2 := startMessageSendCard(t, h.Service, "server", "s1", string(args))
		if card2.LintReport != nil && len(card2.LintReport.SoftHints) > 0 {
			t.Fatalf("allow_long=true should suppress EN length soft hints, got %+v", card2.LintReport.SoftHints)
		}
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card2.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done2

		// single_ask alone must not trigger false NEW_NUMBER/NEW_STATUS hard blocks, and cannot bypass UNPROMPTED_COMMITMENT.
		cardAsk, doneAsk := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"P99 已从 800ms 降到 120ms，已修复","idempotency_key":"brief-ask-ok","msg_type":"ask","single_ask":"确认是否提前发版"}`) // i18n-ignore: test fixture
		if cardAsk.LintReport != nil && len(cardAsk.LintReport.HardBlocks) > 0 {
			t.Fatalf("single_ask without source_facts caused false hard blocks: %+v", cardAsk.LintReport.HardBlocks)
		}
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: cardAsk.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-doneAsk
		cardCommit, doneCommit := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"要不我先帮你改一下配置","idempotency_key":"brief-ask-bypass","single_ask":"要不我先帮你改一下配置"}`) // i18n-ignore: test fixture
		if cardCommit.LintReport == nil || len(cardCommit.LintReport.HardBlocks) == 0 {
			t.Fatalf("single_ask must not bypass UNPROMPTED_COMMITMENT, got %+v", cardCommit.LintReport)
		}
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: cardCommit.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-doneCommit
	})
}
