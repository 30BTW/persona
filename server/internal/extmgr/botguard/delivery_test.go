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

func testCardJSON(withImage, withLink bool, imgKey, linkURL string) string {
	c := botcard.NewCard("Summary", botcard.Blue, "Summary").Markdown("Body prose.")
	if withImage {
		c.Body.Elements = append(c.Body.Elements, botcard.ImageBlock(imgKey, "Architecture diagram"))
	}
	if withLink {
		c.Link("Open docs", linkURL)
	}
	return c.JSON()
}

func TestIsInvalidImageKeyError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "230099 with ErrCode 200570",
			err:  &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content, ext=ErrCode: 200570, ErrMsg: bad img"},
			want: true,
		},
		{
			name: "230099 with ErrCode no space",
			err:  &botcard.APIError{Op: "send", Code: 230099, Msg: "ErrCode:200570"},
			want: true,
		},
		{
			name: "230099 with case-insensitive phrase",
			err:  &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed: Card Contains Invalid Image Keys in element"},
			want: true,
		},
		{
			name: "wrapped text error with 230099 and ErrCode 200570",
			err:  errors.New("feishu reply: 230099 Failed to create card content, ErrCode: 200570"),
			want: true,
		},
		{
			name: "230099 with lowercase errcode 200570",
			err:  &botcard.APIError{Op: "reply", Code: 230099, Msg: "errcode: 200570"},
			want: true,
		},
		{
			name: "230001 invalid image key",
			err:  &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image key"},
			want: true,
		},
		{
			name: "230001 mixed-case invalid image key",
			err:  &botcard.APIError{Op: "update card", Code: 230001, Msg: "Invalid Image Key in element"},
			want: true,
		},
		{
			name: "230001 invalid img_key",
			err:  &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid img_key: img_v3_bad"},
			want: true,
		},
		{
			name: "230001 invalid image_key",
			err:  &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image_key"},
			want: true,
		},
		{
			name: "230001 image key is invalid",
			err:  &botcard.APIError{Op: "reply", Code: 230001, Msg: "image key is invalid"},
			want: true,
		},
		{
			name: "wrapped text error with 230001 invalid image key",
			err:  errors.New("feishu update card: 230001 invalid image key"),
			want: true,
		},
		{
			name: "230001 This message is NOT a card rejected",
			err:  &botcard.APIError{Op: "update card", Code: 230001, Msg: "This message is NOT a card"},
			want: false,
		},
		{
			name: "230001 Only interactive messages can be updated rejected",
			err:  &botcard.APIError{Op: "update card", Code: 230001, Msg: "Only interactive messages can be updated"},
			want: false,
		},
		{
			name: "230001 NotCard wording takes precedence over invalid image key text",
			err:  &botcard.APIError{Op: "update card", Code: 230001, Msg: "This message is NOT a card: invalid image key"},
			want: false,
		},
		{
			name: "230001 unrelated invalid receive_id rejected",
			err:  &botcard.APIError{Op: "send", Code: 230001, Msg: "invalid receive_id"},
			want: false,
		},
		{
			name: "230001 unrelated invalid open_id rejected",
			err:  &botcard.APIError{Op: "send", Code: 230001, Msg: "invalid open_id"},
			want: false,
		},
		{
			name: "230001 unrelated invalid chat_id rejected",
			err:  &botcard.APIError{Op: "send", Code: 230001, Msg: "invalid chat_id"},
			want: false,
		},
		{
			name: "230001 unrelated invalid open_url rejected",
			err:  &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_url"},
			want: false,
		},
		{
			name: "230001 generic invalid parameter rejected",
			err:  &botcard.APIError{Op: "reply", Code: 230001, Msg: "Your request contains an invalid request parameter."},
			want: false,
		},
		{
			name: "230099 generic card creation error",
			err:  &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"},
			want: false,
		},
		{
			name: "230099 ErrCode 2005701 boundary mismatch",
			err:  &botcard.APIError{Op: "reply", Code: 230099, Msg: "ErrCode: 2005701"},
			want: false,
		},
		{
			name: "230099 prefixed ErrCode word boundary mismatch",
			err:  &botcard.APIError{Op: "reply", Code: 230099, Msg: "MyErrCode: 200570"},
			want: false,
		},
		{
			name: "non-230099 code with 200570 message rejected",
			err:  &botcard.APIError{Op: "reply", Code: 99992402, Msg: "ErrCode: 200570 card contains invalid image keys"},
			want: false,
		},
		{
			name: "230025 with invalid image keys message rejected",
			err:  &botcard.APIError{Op: "reply", Code: 230025, Msg: "card contains invalid image keys"},
			want: false,
		},
		{
			name: "99992402 with invalid image key message rejected",
			err:  &botcard.APIError{Op: "reply", Code: 99992402, Msg: "invalid image key"},
			want: false,
		},
		{
			name: "zero error code with invalid image key message rejected",
			err:  errors.New("invalid image key"),
			want: false,
		},
		{
			name: "zero error code with 200570 message rejected",
			err:  errors.New("ErrCode: 200570 card contains invalid image keys"),
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isInvalidImageKeyError(tc.err); got != tc.want {
				t.Fatalf("isInvalidImageKeyError(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

func TestPostCardTargetedDowngradeOrder(t *testing.T) {
	const (
		imgKey  = "img_v3_valid_diagram_01"
		linkURL = "https://example.com/docs"
	)
	bothCard := testCardJSON(true, true, imgKey, linkURL)
	errInvalidImgCode := &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content, ext=ErrCode: 200570"}
	errInvalidImgPhrase := &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed: Card Contains Invalid Image Keys"}
	errGenericReject := &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}

	t.Run("valid image plus bad link button on non-200570 strips link button first and preserves image", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, "open_url") {
					return errGenericReject
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback", "tgt-link", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (initial + StripLinkButtons): %+v", len(calls), calls)
		}
		if calls[0].uuid != "k:tgt-link:c" || calls[1].uuid != "k:tgt-link:s" {
			t.Fatalf("uuids = [%s, %s], want [k:tgt-link:c, k:tgt-link:s]", calls[0].uuid, calls[1].uuid)
		}
		if calls[1].msgType != botcard.TypeInteractive {
			t.Fatalf("retry msgType = %q, want interactive", calls[1].msgType)
		}
		if strings.Contains(calls[1].content, "open_url") {
			t.Fatalf("delivered card still contains open_url: %s", calls[1].content)
		}
		if !strings.Contains(calls[1].content, `"tag":"img"`) || !strings.Contains(calls[1].content, imgKey) {
			t.Fatalf("delivered card lost valid image: %s", calls[1].content)
		}
	})

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "230099 ErrCode 200570", err: errInvalidImgCode},
		{name: "230099 invalid image keys phrase", err: errInvalidImgPhrase},
		{name: "230001 invalid image key", err: &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image key"}},
		{name: "230001 invalid img_key", err: &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid img_key"}},
		{name: "230001 invalid image_key", err: &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image_key"}},
		{name: "230001 image key is invalid", err: &botcard.APIError{Op: "reply", Code: 230001, Msg: "image key is invalid"}},
	} {
		t.Run("bad image plus valid link button on "+tc.name+" strips image first and preserves link button", func(t *testing.T) {
			f := &fakeDeliverySender{
				handler: func(c fakeDeliveryCall) error {
					if strings.Contains(c.content, `"tag":"img"`) {
						return tc.err
					}
					return nil
				},
			}
			id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback", "tgt-img", false, false, nil, nil, nil)
			if err != nil || id != "om_ok" {
				t.Fatalf("id=%q err=%v", id, err)
			}
			calls := f.snapshot()
			if len(calls) != 2 {
				t.Fatalf("calls = %d, want 2 (initial + StripImages): %+v", len(calls), calls)
			}
			if calls[0].uuid != "k:tgt-img:c" || calls[1].uuid != "k:tgt-img:i" {
				t.Fatalf("uuids = [%s, %s], want [k:tgt-img:c, k:tgt-img:i]", calls[0].uuid, calls[1].uuid)
			}
			if strings.Contains(calls[1].content, `"tag":"img"`) {
				t.Fatalf("delivered card still contains img element: %s", calls[1].content)
			}
			if !strings.Contains(calls[1].content, "open_url") || !strings.Contains(calls[1].content, linkURL) {
				t.Fatalf("delivered card lost valid link button: %s", calls[1].content)
			}
		})
	}

	t.Run("non-image 99992402 strips link button first and preserves image when retry 1 succeeds", func(t *testing.T) {
		err99992402 := &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, "open_url") {
					return err99992402
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback", "tgt-99992402", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (c -> s): %+v", len(calls), calls)
		}
		if calls[0].uuid != "k:tgt-99992402:c" || calls[1].uuid != "k:tgt-99992402:s" {
			t.Fatalf("uuids = [%s, %s], want [k:tgt-99992402:c, k:tgt-99992402:s]", calls[0].uuid, calls[1].uuid)
		}
		if strings.Contains(calls[1].content, "open_url") || !strings.Contains(calls[1].content, imgKey) {
			t.Fatalf("retry should strip open_url and preserve image: %s", calls[1].content)
		}
	})

	t.Run("non-image 99992402 chains link strip then image strip when both are rejected", func(t *testing.T) {
		err99992402 := &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, "open_url") || strings.Contains(c.content, `"tag":"img"`) {
					return err99992402
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback", "chain-99992402", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (c -> s -> b): %+v", len(calls), calls)
		}
		wantUUIDs := []string{"k:chain-99992402:c", "k:chain-99992402:s", "k:chain-99992402:b"}
		for i, want := range wantUUIDs {
			if calls[i].uuid != want {
				t.Fatalf("call[%d].uuid = %q, want %q", i, calls[i].uuid, want)
			}
		}
		if strings.Contains(calls[1].content, "open_url") || !strings.Contains(calls[1].content, `"tag":"img"`) {
			t.Fatalf("second attempt should strip links only: %s", calls[1].content)
		}
		if strings.Contains(calls[2].content, "open_url") || strings.Contains(calls[2].content, `"tag":"img"`) {
			t.Fatalf("third attempt should strip both links and images: %s", calls[2].content)
		}
	})

	t.Run("unrelated 230001 invalid open_id does not classify as invalid image key", func(t *testing.T) {
		errOpenID := &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_id"}
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, "open_url") {
					return errOpenID
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback", "open-id", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 2 || calls[1].uuid != "k:open-id:s" {
			t.Fatalf("calls = %+v, want 2 calls with link-strip retry k:open-id:s", calls)
		}
		if !strings.Contains(calls[1].content, imgKey) {
			t.Fatalf("unrelated 230001 open_id must preserve image on first retry: %s", calls[1].content)
		}
	})

	t.Run("both bad image and bad link button on 200570 strips image then link button", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, `"tag":"img"`) {
					return errInvalidImgCode
				}
				if strings.Contains(c.content, "open_url") {
					return errGenericReject
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback", "both-200570", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (c -> i -> b): %+v", len(calls), calls)
		}
		wantUUIDs := []string{"k:both-200570:c", "k:both-200570:i", "k:both-200570:b"}
		for i, want := range wantUUIDs {
			if calls[i].uuid != want {
				t.Fatalf("call[%d].uuid = %q, want %q", i, calls[i].uuid, want)
			}
		}
		if strings.Contains(calls[1].content, `"tag":"img"`) || !strings.Contains(calls[1].content, "open_url") {
			t.Fatalf("second attempt should strip images only: %s", calls[1].content)
		}
		if strings.Contains(calls[2].content, `"tag":"img"`) || strings.Contains(calls[2].content, "open_url") {
			t.Fatalf("third attempt should strip both images and link buttons: %s", calls[2].content)
		}
	})

	t.Run("both bad image and bad link button on non-200570 strips link button then image", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, "open_url") {
					return errGenericReject
				}
				if strings.Contains(c.content, `"tag":"img"`) {
					return errInvalidImgCode
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback", "both-gen", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (c -> s -> b): %+v", len(calls), calls)
		}
		wantUUIDs := []string{"k:both-gen:c", "k:both-gen:s", "k:both-gen:b"}
		for i, want := range wantUUIDs {
			if calls[i].uuid != want {
				t.Fatalf("call[%d].uuid = %q, want %q", i, calls[i].uuid, want)
			}
		}
		if strings.Contains(calls[1].content, "open_url") || !strings.Contains(calls[1].content, `"tag":"img"`) {
			t.Fatalf("second attempt should strip link buttons only: %s", calls[1].content)
		}
		if strings.Contains(calls[2].content, `"tag":"img"`) || strings.Contains(calls[2].content, "open_url") {
			t.Fatalf("third attempt should strip both link buttons and images: %s", calls[2].content)
		}
	})

	t.Run("image-only card on non-200570 directly strips image with suffix i", func(t *testing.T) {
		imgOnlyCard := testCardJSON(true, false, imgKey, "")
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, `"tag":"img"`) {
					return errGenericReject
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", imgOnlyCard, "fallback", "img-only", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (c -> i): %+v", len(calls), calls)
		}
		if calls[0].uuid != "k:img-only:c" || calls[1].uuid != "k:img-only:i" {
			t.Fatalf("uuids = [%s, %s], want [k:img-only:c, k:img-only:i]", calls[0].uuid, calls[1].uuid)
		}
	})

	t.Run("link-only card on 200570 directly strips link buttons with suffix s", func(t *testing.T) {
		linkOnlyCard := testCardJSON(false, true, "", linkURL)
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if strings.Contains(c.content, "open_url") {
					return errInvalidImgCode
				}
				return nil
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", linkOnlyCard, "fallback", "link-only", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (c -> s): %+v", len(calls), calls)
		}
		if calls[0].uuid != "k:link-only:c" || calls[1].uuid != "k:link-only:s" {
			t.Fatalf("uuids = [%s, %s], want [k:link-only:c, k:link-only:s]", calls[0].uuid, calls[1].uuid)
		}
	})

	t.Run("full degradation through card variants to post and plain text uses distinct UUIDs", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				switch c.msgType {
				case botcard.TypeInteractive:
					return errGenericReject
				case botcard.TypePost:
					return &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
				default:
					return nil
				}
			},
		}
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "plain body", "full-deg", false, false, nil, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		wantUUIDs := []string{"k:full-deg:c", "k:full-deg:s", "k:full-deg:b", "k:full-deg:f", "k:full-deg:t"}
		if len(calls) != len(wantUUIDs) {
			t.Fatalf("calls = %d, want %d: %+v", len(calls), len(wantUUIDs), calls)
		}
		for i, want := range wantUUIDs {
			if calls[i].uuid != want {
				t.Fatalf("call[%d].uuid = %q, want %q", i, calls[i].uuid, want)
			}
		}
	})
}

func TestPostCardDefaultFallbackBeforeEmpty403Recovery(t *testing.T) {
	empty403 := fakeHTTPStatusErr{status: http.StatusForbidden, msg: "feishu reply: HTTP 403"}
	card := testCardJSON(true, true, "img_v3_diagram_403", "https://example.com/item")

	t.Run("initial card empty 403 resolves defaultFallback and recovers once", func(t *testing.T) {
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				if c.msgType == botcard.TypeInteractive {
					return empty403
				}
				return nil
			},
		}
		defaultCalls := 0
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "", "def-403", false, false, func() string {
			defaultCalls++
			return "Fallback command `sleep 70` failed to render as card."
		}, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		if defaultCalls != 1 {
			t.Fatalf("defaultFallback calls = %d, want 1", defaultCalls)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (card 403 + quoted post): %+v", len(calls), calls)
		}
		if calls[1].msgType != botcard.TypePost || calls[1].uuid != "k:def-403:q" {
			t.Fatalf("recovery call = %+v, want post with uuid k:def-403:q", calls[1])
		}
		if !strings.Contains(calls[1].content, "\u201Csleep 70\u201D") || strings.Contains(calls[1].content, "`sleep 70`") {
			t.Fatalf("recovery content did not quote defaultFallback inline code: %s", calls[1].content)
		}
	})

	t.Run("downgrade retry hitting empty 403 resolves defaultFallback and recovers once", func(t *testing.T) {
		attempt := 0
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				attempt++
				switch attempt {
				case 1:
					return &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}
				case 2:
					return empty403
				default:
					return nil
				}
			},
		}
		defaultCalls := 0
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "", "def-retry-403", false, false, func() string {
			defaultCalls++
			return "Run `check-status` instead."
		}, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		if defaultCalls != 1 {
			t.Fatalf("defaultFallback calls = %d, want 1", defaultCalls)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (c 230099, s 403, q post): %+v", len(calls), calls)
		}
		if calls[1].uuid != "k:def-retry-403:s" || calls[2].uuid != "k:def-retry-403:q" {
			t.Fatalf("uuids = [%s, %s, %s]", calls[0].uuid, calls[1].uuid, calls[2].uuid)
		}
	})

	t.Run("defaultFallback stays lazy when card succeeds", func(t *testing.T) {
		f := &fakeDeliverySender{}
		defaultCalls := 0
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", card, "", "def-lazy", false, false, func() string {
			defaultCalls++
			return "unused `code`"
		}, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		if defaultCalls != 0 {
			t.Fatalf("defaultFallback calls = %d, want 0 on card success", defaultCalls)
		}
	})

	t.Run("defaultFallback runs once across post fallback and plain text empty 403 recovery", func(t *testing.T) {
		plainCard := botcard.NewCard("Plain", botcard.Blue, "Plain").Markdown("body").JSON()
		f := &fakeDeliverySender{
			handler: func(c fakeDeliveryCall) error {
				switch c.msgType {
				case botcard.TypeInteractive:
					return &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}
				case botcard.TypePost:
					return &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
				case botcard.TypeText:
					if strings.Contains(c.content, "`cmd`") {
						return empty403
					}
					return nil
				default:
					return nil
				}
			},
		}
		defaultCalls := 0
		id, err := PostCard(context.Background(), f, "oc_1", "om_p", plainCard, "", "def-once", false, false, func() string {
			defaultCalls++
			return "Run `cmd` here."
		}, nil, nil)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		if defaultCalls != 1 {
			t.Fatalf("defaultFallback calls = %d, want 1", defaultCalls)
		}
		calls := f.snapshot()
		if len(calls) != 4 || calls[3].uuid != "k:def-once:q" {
			t.Fatalf("unexpected calls: %+v", calls)
		}
	})
}

func TestPostCardNonContentErrorNoDowngrade(t *testing.T) {
	bothCard := testCardJSON(true, true, "img_v3_valid_diagram_02", "https://example.com/docs")
	cases := []struct {
		name string
		err  error
	}{
		{name: "bot not in chat 230002", err: &botcard.APIError{Op: "reply", Code: 230002, Msg: "not in chat"}},
		{name: "rate limited 230020", err: &botcard.APIError{Op: "reply", Code: 230020, Msg: "too many requests"}},
		{name: "missing permission 99991672", err: &botcard.APIError{Op: "reply", Code: 99991672, Msg: "no permission"}},
		{name: "not a card 230001", err: &botcard.APIError{Op: "reply", Code: 230001, Msg: "This message is NOT a card"}},
		{name: "invalid receive_id 230001", err: &botcard.APIError{Op: "send", Code: 230001, Msg: "invalid receive_id"}},
		{name: "transport error", err: errors.New("dial tcp: connection reset by peer")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDeliverySender{
				handler: func(fakeDeliveryCall) error { return tc.err },
			}
			_, err := PostCard(context.Background(), f, "oc_1", "om_p", bothCard, "fallback `cmd`", "non-content", false, true, nil, nil, nil)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if calls := f.snapshot(); len(calls) != 1 {
				t.Fatalf("calls = %d, want 1 (non-content error must not downgrade): %+v", len(calls), calls)
			}
		})
	}
}
