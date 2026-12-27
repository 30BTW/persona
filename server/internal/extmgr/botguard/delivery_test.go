package botguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
)

type fakeDeliveryCall struct {
	msgType string
	content string
	uuid    string
}

type fakeHTTPStatusErr struct {
	status int
	msg    string
}

func (e fakeHTTPStatusErr) Error() string   { return e.msg }
func (e fakeHTTPStatusErr) HTTPStatus() int { return e.status }

type fakeDeliverySender struct {
	mu      sync.Mutex
	calls   []fakeDeliveryCall
	handler func(c fakeDeliveryCall) error
}

func (f *fakeDeliverySender) record(msgType, content, uuid string) (string, error) {
	c := fakeDeliveryCall{msgType: msgType, content: content, uuid: uuid}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	fn := f.handler
	f.mu.Unlock()
	if fn != nil {
		if err := fn(c); err != nil {
			return "", err
		}
	}
	return "om_ok", nil
}

func (f *fakeDeliverySender) Send(_ context.Context, _, _, msgType, content, uuid string) (string, error) {
	return f.record(msgType, content, uuid)
}

func (f *fakeDeliverySender) Reply(_ context.Context, _, msgType, content, uuid string, _ bool) (string, error) {
	return f.record(msgType, content, uuid)
}

func (f *fakeDeliverySender) snapshot() []fakeDeliveryCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeDeliveryCall{}, f.calls...)
}

func decodeTextContent(t *testing.T, content string) string {
	t.Helper()
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		t.Fatalf("decode text content %q: %v", content, err)
	}
	return payload.Text
}

// When card and rich-text delivery both fail and degrade to plain text, PostCard must
// neutralize `<at ...>` / `</at>` tags before truncation so prose cannot trigger `@all` in a group.
func TestNeutralizeLarkAtTagsInPlainTextFallback(t *testing.T) {
	f := &fakeDeliverySender{
		handler: func(c fakeDeliveryCall) error {
			switch c.msgType {
			case botcard.TypeInteractive:
				return &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}
			case botcard.TypePost:
				return &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
			default:
				return nil
			}
		},
	}
	card := botcard.NewCard("Reply", botcard.Blue, "Reply").Markdown("body").JSON()
	fallback := `Mention example: <at user_id="all">所有人</at> and orphan <AT id=all> / </at>` // i18n-ignore

	id, err := PostCard(context.Background(), f, "oc_group", "om_p", card, fallback, "at-key", false, false, nil, nil, nil)
	if err != nil || id != "om_ok" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	calls := f.snapshot()
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3 (card, post, text): %+v", len(calls), calls)
	}
	if calls[2].msgType != botcard.TypeText {
		t.Fatalf("third call msgType = %q, want text", calls[2].msgType)
	}
	text := decodeTextContent(t, calls[2].content)
	lower := strings.ToLower(text)
	if strings.Contains(lower, "<at ") || strings.Contains(lower, "<at>") || strings.Contains(lower, "</at") {
		t.Fatalf("plain text fallback sent active at-tag: %q", text)
	}
	if !strings.Contains(text, "所有人") { // i18n-ignore
		t.Fatalf("plain text fallback lost label text: %q", text)
	}
	if calls[2].uuid != "k:at-key:t" {
		t.Fatalf("plain text uuid = %q, want k:at-key:t", calls[2].uuid)
	}
}

// Empty HTTP 403 gateway rejections recover once with QuoteInlineCode(fallback) under an independent
// derived idempotency key, degrade to neutralized plain text if PostRejected, and never loop.
func TestGatewayEmpty403InlineCodeRecovery(t *testing.T) {
	empty403 := fakeHTTPStatusErr{status: http.StatusForbidden, msg: "feishu reply: HTTP 403"}

	t.Run("card empty 403 recovers once via quoted rich text with derived key", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if c.msgType == botcard.TypeInteractive {
					return empty403
				}
				return nil
			},
		}
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()
		fallback := "Run `sleep 70` to test."
		var rememberedKind string

		id, err := PostCard(context.Background(), f, "oc_1", "om_p", card, fallback, "gw-key", false, false, nil, func(_, kind string) { rememberedKind = kind }, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (card 403, quoted post): %+v", len(calls), calls)
		}
		if calls[1].msgType != botcard.TypePost {
			t.Fatalf("recovery msgType = %q, want post", calls[1].msgType)
		}
		if !strings.Contains(calls[1].content, "\u201Csleep 70\u201D") || strings.Contains(calls[1].content, "`sleep 70`") {
			t.Fatalf("recovery content did not quote inline code: %s", calls[1].content)
		}
		if calls[0].uuid != "k:gw-key:c" || calls[1].uuid != "k:gw-key:q" {
			t.Fatalf("uuids = [%s, %s], want [k:gw-key:c, k:gw-key:q]", calls[0].uuid, calls[1].uuid)
		}
		if rememberedKind != botcard.TypePost {
			t.Fatalf("remembered kind = %q, want post", rememberedKind)
		}
	})

	t.Run("quoted rich text PostRejected degrades to neutralized plain text within UUID cap", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				switch c.msgType {
				case botcard.TypeInteractive:
					return empty403
				case botcard.TypePost:
					return &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
				default:
					return nil
				}
			},
		}
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()
		fallback := `<at user_id="all">everyone</at> run ` + "`sleep 70`"
		longKey := strings.Repeat("a", 60)

		id, err := PostCard(context.Background(), f, "oc_1", "om_p", card, fallback, longKey, false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (card 403, quoted post 99992402, quoted text): %+v", len(calls), calls)
		}
		if calls[2].msgType != botcard.TypeText {
			t.Fatalf("third call msgType = %q, want text", calls[2].msgType)
		}
		for i, c := range calls {
			if len(c.uuid) > MaxUUID {
				t.Fatalf("call[%d] uuid len %d exceeds %d: %q", i, len(c.uuid), MaxUUID, c.uuid)
			}
		}
		if calls[1].uuid == calls[2].uuid || calls[0].uuid == calls[2].uuid {
			t.Fatalf("uuids must be distinct: %q, %q, %q", calls[0].uuid, calls[1].uuid, calls[2].uuid)
		}
		text := decodeTextContent(t, calls[2].content)
		if strings.Contains(strings.ToLower(text), "<at ") {
			t.Fatalf("quoted plain text fallback did not neutralize at-tag: %q", text)
		}
		if !strings.Contains(text, "\u201Csleep 70\u201D") {
			t.Fatalf("quoted plain text fallback lost quoted code: %q", text)
		}
	})

	t.Run("repeated empty 403 stops after one recovery attempt without looping", func(t *testing.T) {
		f := &fakeDeliverySender{handler: func(fakeDeliveryCall) error { return empty403 }}
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		if _, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "Run `sleep 70`", "loop-key", false, false, nil, nil, nil); !botcard.GatewayEmpty403(err) {
			t.Fatalf("err = %v, want GatewayEmpty403", err)
		}
		if calls := f.snapshot(); len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (initial + 1 recovery attempt): %+v", len(calls), calls)
		}
	})

	t.Run("empty 403 without inline code does not retry", func(t *testing.T) {
		f := &fakeDeliverySender{handler: func(fakeDeliveryCall) error { return empty403 }}
		card := botcard.NewCard("Plain", botcard.Blue, "Plain").Markdown("plain body").JSON()

		if _, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "plain body without code", "no-code", false, false, nil, nil, nil); !botcard.GatewayEmpty403(err) {
			t.Fatalf("err = %v, want GatewayEmpty403", err)
		}
		if calls := f.snapshot(); len(calls) != 1 {
			t.Fatalf("calls = %d, want 1 (no inline code to quote): %+v", len(calls), calls)
		}
	})

	t.Run("HTTP 403 with business code 99991672 does not trigger empty 403 recovery", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(fakeDeliveryCall) error {
				return &botcard.APIError{Op: "reply", Code: 99991672, Msg: "no permission"}
			},
		}
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		_, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "Run `sleep 70`", "perm-key", false, false, nil, nil, nil)
		if err == nil || botcard.ErrorCode(err) != 99991672 {
			t.Fatalf("err = %v, want APIError 99991672", err)
		}
		if calls := f.snapshot(); len(calls) != 1 {
			t.Fatalf("calls = %d, want 1 (business-code 403 must not retry): %+v", len(calls), calls)
		}
	})

	t.Run("rich text fallback hitting empty 403 recovers once via quoted rich text", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if c.msgType == botcard.TypeInteractive {
					return &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}
				}
				if c.msgType == botcard.TypePost && strings.Contains(c.content, "`sleep 70`") {
					return empty403
				}
				return nil
			},
		}
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		id, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "Run `sleep 70`", "post-403", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (card 230099, post 403, quoted post): %+v", len(calls), calls)
		}
		if calls[2].uuid != "k:post-403:q" || !strings.Contains(calls[2].content, "\u201Csleep 70\u201D") {
			t.Fatalf("recovery call invalid: %+v", calls[2])
		}
	})

	t.Run("plain text fallback hitting empty 403 recovers once via quoted plain text", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				switch c.msgType {
				case botcard.TypeInteractive:
					return &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}
				case botcard.TypePost:
					return &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
				case botcard.TypeText:
					if strings.Contains(c.content, "`sleep 70`") {
						return empty403
					}
					return nil
				default:
					return nil
				}
			},
		}
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		id, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "Run `sleep 70`", "text-403", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 4 {
			t.Fatalf("calls = %d, want 4 (card, post, text 403, quoted text): %+v", len(calls), calls)
		}
		if calls[3].msgType != botcard.TypeText || calls[3].uuid != "k:text-403:q" {
			t.Fatalf("recovery call invalid: %+v", calls[3])
		}
		if !strings.Contains(decodeTextContent(t, calls[3].content), "\u201Csleep 70\u201D") {
			t.Fatalf("recovery text missing quoted inline code: %s", calls[3].content)
		}
	})
}

// Content-audit and permanent refusal codes must fail fast on the first card send without burning
// link-strip, rich-text, or plain-text fallback retries.
func TestSensitiveAndPermanentRefusalNoFallbackRetry(t *testing.T) {
	cardWithLink := botcard.NewCard("Title", botcard.Blue, "Title").Markdown("body").Link("Open", "https://example.com").JSON()
	codes := []int{230028, 230022, 11312, 11248, 18054, 230019, 230029, 230038, 230054, 230075, 230111, 232009}
	for _, code := range codes {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f := &fakeDeliverySender{
				handler: func(fakeDeliveryCall) error {
					return &botcard.APIError{Op: "reply", Code: code, Msg: "card refused"}
				},
			}
			_, err := PostCard(context.Background(), f, "oc_1", "om_p", cardWithLink, "fallback body", "audit-key", false, true, nil, nil, nil)
			if err == nil || botcard.ErrorCode(err) != code {
				t.Fatalf("code %d: err = %v, want APIError %d", code, err, code)
			}
			if !botcard.Refused(err) {
				t.Fatalf("code %d: Refused(err) = false, want true", code)
			}
			if calls := f.snapshot(); len(calls) != 1 {
				t.Fatalf("code %d triggered %d calls, want 1 (no fallback retries): %+v", code, len(calls), calls)
			}
		})
	}
}

func TestReplyOrSendNetworkErrorDoesNotDetour(t *testing.T) {
	f := &fakeDeliverySender{
		handler: func(fakeDeliveryCall) error {
			return errors.New("connection reset by peer")
		},
	}
	id, rerouted, err := ReplyOrSend(context.Background(), f, "oc_1", "om_p", botcard.TypeText, botcard.TextContent("hi"), "r:om_p:t", false, false, nil)
	if err == nil || id != "" || rerouted {
		t.Fatalf("id=%q rerouted=%t err=%v, want transport error without detour", id, rerouted, err)
	}
	if calls := f.snapshot(); len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
}
