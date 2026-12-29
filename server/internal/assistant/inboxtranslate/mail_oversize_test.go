package inboxtranslate

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type codedOversize struct {
	code   string
	status int
	msg    string
}

func (e codedOversize) Error() string   { return e.msg }
func (e codedOversize) Code() string    { return e.code }
func (e codedOversize) HTTPStatus() int { return e.status }

type langRecorder struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (w langRecorder) Lang() i18n.Lang { return w.lang }

func TestTranslateFailureOfMailOversize(t *testing.T) {
	words := i18n.T(i18n.En, "inbox-errors.translation_too_large")
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"coded message", codedOversize{code: inboxsend.CodeMailMessageTooLarge, status: http.StatusRequestEntityTooLarge, msg: "large"}, inboxsend.CodeMailMessageTooLarge},
		{"rpc message", &rpc.Error{Code: inboxsend.CodeMailMessageTooLarge, Message: "large"}, inboxsend.CodeMailMessageTooLarge},
		{"wrapped rpc attachment", fmt.Errorf("wrap: %w", &rpc.Error{Code: inboxsend.CodeMailAttachmentTooLarge}), inboxsend.CodeMailAttachmentTooLarge},
		{"rpc response", &rpc.Error{Code: inboxsend.CodeMailResponseTooLarge}, inboxsend.CodeMailResponseTooLarge},
		{"rpc too large", &rpc.Error{Code: inboxsend.CodeTooLarge}, inboxsend.CodeTooLarge},
		{"status only", codedOversize{status: http.StatusRequestEntityTooLarge, msg: "large"}, inboxsend.CodeMailMessageTooLarge},
		{"frame limit", rpc.ErrMessageTooLarge, inboxsend.CodeMailMessageTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := translateFailureOf(tc.err)
			if f.gateway || f.status != http.StatusRequestEntityTooLarge || f.code != tc.code ||
				f.words == nil || f.words.Error() != words {
				t.Fatalf("failure = %+v, want 413 code %q words %q", f, tc.code, words)
			}
		})
	}
	other := codedOversize{code: "mail_account_unknown", status: http.StatusNotFound, msg: "account gone"}
	f := translateFailureOf(other)
	if f.gateway || f.status != http.StatusNotFound || f.code != "mail_account_unknown" || f.words.Error() != "account gone" {
		t.Fatalf("non-oversize failure = %+v", f)
	}
	if f := translateFailureOf(errors.New("other")); !f.gateway || f.status != http.StatusBadGateway {
		t.Fatalf("generic failure = %+v, want gateway 502", f)
	}
}

func TestTranslateMailRouteOversizeIsLocalized413(t *testing.T) {
	_, h := newSwitchHost(t)
	oversize := &rpc.Error{Code: inboxsend.CodeMailMessageTooLarge, Message: "message too large: 60 bytes, the limit is 50"}
	h.mailErr = oversize
	body := `{"account_id":"a","uid":9,"target":"zh-Hans"}`
	handler := h.Route("POST /api/v1/translate/mail")
	if handler == nil {
		t.Fatal("mail translate route not registered")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		w := langRecorder{ResponseRecorder: httptest.NewRecorder(), lang: lang}
		handler(w, httptest.NewRequest(http.MethodPost, "/api/v1/translate/mail", strings.NewReader(body)))
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s: status = %d, want 413 (body %s)", lang, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: body %q: %v", lang, w.Body.String(), err)
		}
		want := i18n.T(lang, "inbox-errors.translation_too_large")
		if out["code"] != inboxsend.CodeMailMessageTooLarge || out["error"] != want {
			t.Fatalf("%s: body = %v, want code %q error %q", lang, out, inboxsend.CodeMailMessageTooLarge, want)
		}
	}
	if h.calls.Load() != 0 {
		t.Fatalf("model calls = %d, want 0", h.calls.Load())
	}
}

func TestTranslateMailRouteCodedOversizeIs413(t *testing.T) {
	_, h := newSwitchHost(t)
	h.mailErr = codedOversize{code: inboxsend.CodeMailMessageTooLarge, status: http.StatusRequestEntityTooLarge, msg: "large"}
	w := langRecorder{ResponseRecorder: httptest.NewRecorder(), lang: i18n.Ja}
	h.Route("POST /api/v1/translate/mail")(w, httptest.NewRequest(http.MethodPost, "/api/v1/translate/mail",
		strings.NewReader(`{"account_id":"a","uid":9,"target":"zh-Hans"}`)))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (body %s)", w.Code, w.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out["code"] != inboxsend.CodeMailMessageTooLarge || out["error"] != i18n.T(i18n.Ja, "inbox-errors.translation_too_large") {
		t.Fatalf("body = %v", out)
	}
}

func TestTranslateStreamOversizeEndToEnd(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			_, h := newSwitchHost(t)
			h.failModel(http.StatusRequestEntityTooLarge, `{"error":{"type":"request_too_large","message":"synthetic upstream oversize"}}`)
			handler := h.Route("POST /api/v1/translate/message")
			if handler == nil {
				t.Fatal("stream translate route not registered")
			}
			start := httptest.NewRequest(http.MethodPost, "/api/v1/translate/message",
				strings.NewReader(`{"text":"Hello there, my friend.","target":"zh-Hans","stream":true}`))
			start = start.WithContext(i18n.With(start.Context(), lang))
			w := httptest.NewRecorder()
			handler(w, start)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: start status = %d, want 200 (body %s)", lang, w.Code, w.Body.String())
			}
			var poll ReplyPoll
			if err := json.Unmarshal(w.Body.Bytes(), &poll); err != nil {
				t.Fatalf("%s: start body %q: %v", lang, w.Body.String(), err)
			}
			if poll.ID == "" {
				t.Fatalf("%s: start response has no id: %s", lang, w.Body.String())
			}
			events := append([]ReplyEvent{}, poll.Events...)
			after := poll.Next
			var errEvent *ReplyEvent
			deadline := time.Now().Add(5 * time.Second)
			for errEvent == nil {
				for i := range events {
					if events[i].Type == "error" {
						ev := events[i]
						errEvent = &ev
						break
					}
				}
				if errEvent != nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: no error event; events=%+v", lang, events)
				}
				body, _ := json.Marshal(map[string]any{"id": poll.ID, "after": after})
				preq := httptest.NewRequest(http.MethodPost, "/api/v1/translate/message", strings.NewReader(string(body)))
				preq = preq.WithContext(i18n.With(preq.Context(), lang))
				pw := httptest.NewRecorder()
				handler(pw, preq)
				if pw.Code != http.StatusOK {
					t.Fatalf("%s: poll status = %d, want 200 (body %s)", lang, pw.Code, pw.Body.String())
				}
				var next ReplyPoll
				if err := json.Unmarshal(pw.Body.Bytes(), &next); err != nil {
					t.Fatalf("%s: poll body %q: %v", lang, pw.Body.String(), err)
				}
				events = append(events, next.Events...)
				after = next.Next
			}
			want := i18n.T(lang, "inbox-errors.translation_too_large")
			if errEvent.Code != inboxsend.CodeMailMessageTooLarge || errEvent.Error != want || errEvent.Status != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s: error event = %+v, want code %q status 413 error %q",
					lang, errEvent, inboxsend.CodeMailMessageTooLarge, want)
			}
			if h.calls.Load() == 0 {
				t.Fatalf("%s: model was not asked", lang)
			}
		})
	}
}

func TestWriteTranslateErrorOversizeConcurrent(t *testing.T) {
	c, _ := newSwitchHost(t)
	oversize := codedOversize{code: inboxsend.CodeMailMessageTooLarge, status: http.StatusRequestEntityTooLarge, msg: "large"}
	const n = 24
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			lang := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}[i%3]
			w := langRecorder{ResponseRecorder: httptest.NewRecorder(), lang: lang}
			c.writeTranslateError(w, "mail", oversize)
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				errs <- fmt.Errorf("decode: %w", err)
				return
			}
			want := i18n.T(lang, "inbox-errors.translation_too_large")
			if w.Code != http.StatusRequestEntityTooLarge || out["code"] != inboxsend.CodeMailMessageTooLarge || out["error"] != want {
				errs <- fmt.Errorf("status=%d body=%v want 413 %q %q", w.Code, out, inboxsend.CodeMailMessageTooLarge, want)
				return
			}
			errs <- nil
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent error writes did not finish")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}
