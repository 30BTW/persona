package mailhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/server/internal/extmgr/mailhost"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type coded interface {
	error
	Code() string
	HTTPStatus() int
}

type statusError struct {
	status int
	msg    string
}

func (e statusError) Error() string   { return e.msg }
func (e statusError) HTTPStatus() int { return e.status }

func TestClientInvokePreservesStructuredStatusAndCode(t *testing.T) {
	cases := []struct {
		code   string
		status int
	}{
		{"mail_account_unknown", http.StatusNotFound},
		{"mail_message_too_large", http.StatusRequestEntityTooLarge},
		{"mail_attachment_too_large", http.StatusRequestEntityTooLarge},
		{"mail_response_too_large", http.StatusRequestEntityTooLarge},
		{"mail_uid_validity_changed", http.StatusConflict},
		{"mail_unreachable", http.StatusBadGateway},
		{"some_other_code", http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			c := mailhost.NewClient(func(context.Context, string, any, any) error {
				return &rpc.Error{Code: tc.code, Message: "remote detail"}
			})
			err := c.Invoke(context.Background(), "mail.message", nil, nil)
			var c1 coded
			if !errors.As(err, &c1) || c1.Code() != tc.code || c1.HTTPStatus() != tc.status || c1.Error() != "remote detail" {
				t.Fatalf("Invoke error = %T %v, want code %q status %d", err, err, tc.code, tc.status)
			}
		})
	}
}

func TestClientInvokeKnownServiceErrorKeepsSentinel(t *testing.T) {
	for code, want := range map[string]error{
		"mail_account_missing": mailwire.ErrNoAccount,
		"mail_account_exists":  mailwire.ErrAccountExists,
	} {
		c := mailhost.NewClient(func(context.Context, string, any, any) error {
			return &rpc.Error{Code: code, Message: "remote detail"}
		})
		if err := c.Invoke(context.Background(), "mail.message", nil, nil); !errors.Is(err, want) {
			t.Fatalf("Invoke(%s) error = %T %v, want %v", code, err, err, want)
		}
	}
}

func TestClientInvokeMailReplyDoesNotMarkLocalSizeErrorsInDoubt(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"frame limit", rpc.NotSent(rpc.ErrMessageTooLarge)},
		{"not sent", rpc.NotSent(errors.New("local refusal"))},
		{"not written", rpc.NotSent(rpc.ErrNotWritten)},
		{"structured oversize", &rpc.Error{Code: "mail_message_too_large", Message: "message too large"}},
		{"custom oversize", statusError{status: http.StatusRequestEntityTooLarge, msg: "custom oversize"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mailhost.NewClient(func(context.Context, string, any, any) error { return tc.err })
			err := c.Invoke(context.Background(), "mail.reply", nil, nil)
			if errors.Is(err, mailwire.ErrMaybeSent) {
				t.Fatalf("local failure marked in doubt: %v", err)
			}
		})
	}
	c := mailhost.NewClient(func(context.Context, string, any, any) error { return rpc.ErrDropped })
	err := c.Invoke(context.Background(), "mail.reply", nil, nil)
	if !errors.Is(err, mailwire.ErrMaybeSent) {
		t.Fatalf("dropped mail.reply = %v, want ErrMaybeSent", err)
	}
}

func TestHandlerPreservesStructuredErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   string
		text   string
	}{
		{"oversize", &rpc.Error{Code: "mail_message_too_large", Message: "message too large: 60 bytes, the limit is 50"},
			http.StatusRequestEntityTooLarge, "mail_message_too_large", "The mail message is too large."},
		{"custom status", statusError{status: http.StatusRequestEntityTooLarge, msg: "custom oversize"},
			http.StatusRequestEntityTooLarge, "", "Request Entity Too Large"},
		{"missing account", &rpc.Error{Code: "mail_account_unknown", Message: "unknown account"},
			http.StatusNotFound, "mail_account_unknown", "The mail account is not available."},
		{"account missing sentinel", mailwire.ErrNoAccount,
			http.StatusNotFound, "mail_account_missing", "The mail account is not available."},
		{"account exists sentinel", mailwire.ErrAccountExists,
			http.StatusConflict, "mail_account_exists", "The mail account already exists."},
		{"account missing rpc", &rpc.Error{Code: "mail_account_missing", Message: "gone"},
			http.StatusNotFound, "mail_account_missing", "The mail account is not available."},
		{"account exists rpc", &rpc.Error{Code: "mail_account_exists", Message: "taken"},
			http.StatusConflict, "mail_account_exists", "The mail account already exists."},
		{"generic", errors.New("worker stopped"), http.StatusBadGateway, "", "Bad Gateway"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := mailhost.NewClient(func(context.Context, string, any, any) error { return tc.err })
			w := httptest.NewRecorder()
			c.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/a/1", nil))
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.status, w.Body.String())
			}
			if got := w.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
				t.Fatalf("Content-Type = %q", got)
			}
			if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q", got)
			}
			var body map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("body = %q: %v", w.Body.String(), err)
			}
			if body["code"] != tc.code || body["error"] != tc.text {
				t.Fatalf("body = %v, want code %q error %q", body, tc.code, tc.text)
			}
		})
	}
}

func TestHandlerDoesNotLeakInternalErrorText(t *testing.T) {
	markers := []string{"secret-token-abc", "private-mail-body-marker", "203.0.113.10:993", "/home/private/path"}
	secret := "dial 203.0.113.10:993 failed: password=secret-token-abc body=private-mail-body-marker path=/home/private/path"
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"generic", errors.New(secret), http.StatusBadGateway, ""},
		{"coded oversize", &rpc.Error{Code: "mail_message_too_large", Message: secret},
			http.StatusRequestEntityTooLarge, "mail_message_too_large"},
		{"coded conflict", &rpc.Error{Code: "conflict", Message: secret}, http.StatusConflict, "conflict"},
		{"custom status", statusError{status: http.StatusRequestEntityTooLarge, msg: secret},
			http.StatusRequestEntityTooLarge, ""},
		{"unavailable", mailhost.ErrUnavailable, http.StatusNotFound, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := mailhost.NewClient(func(context.Context, string, any, any) error { return tc.err })
			w := httptest.NewRecorder()
			c.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/a/1", nil))
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
			raw := w.Body.String()
			for _, marker := range markers {
				if strings.Contains(raw, marker) {
					t.Fatalf("response leaked %q: %s", marker, raw)
				}
			}
			if tc.code == "" && tc.status == http.StatusNotFound {
				return // http.NotFound writes its fixed plain text
			}
			var body map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("body = %q: %v", raw, err)
			}
			if body["code"] != tc.code || body["error"] == "" || body["error"] == secret {
				t.Fatalf("body = %v, want safe error text and code %q", body, tc.code)
			}
		})
	}
}

func TestHandlerForwardsExtensionHTTPResponse(t *testing.T) {
	c := mailhost.NewClient(func(_ context.Context, _ string, _ any, out any) error {
		resp := out.(*sdk.HTTPResponse)
		resp.Code = http.StatusRequestEntityTooLarge
		resp.Header = http.Header{"Content-Type": {"application/json; charset=utf-8"}}
		resp.Body = []byte(`{"code":"mail_message_too_large","error":"too large"}`)
		return nil
	})
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/a/1", nil))
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), `"code":"mail_message_too_large"`) {
		t.Fatalf("forwarded response = %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
}

func TestHandlerUnavailableIsNotFound(t *testing.T) {
	c := mailhost.NewClient(func(context.Context, string, any, any) error { return mailhost.ErrUnavailable })
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/a/1", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
}

func TestHandlerRequestSizeBoundary(t *testing.T) {
	invoked := 0
	c := mailhost.NewClient(func(_ context.Context, _ string, in any, out any) error {
		invoked++
		if req, ok := in.(sdk.HTTPRequest); ok && len(req.Body) > 0 {
			out.(*sdk.HTTPResponse).Code = http.StatusOK
			out.(*sdk.HTTPResponse).Body = []byte("ok")
		}
		return nil
	})
	tooBig := httptest.NewRequest(http.MethodPost, "/api/v1/mail/send", bytes.NewReader(make([]byte, 1<<20+1)))
	w := httptest.NewRecorder()
	c.Handler().ServeHTTP(w, tooBig)
	if w.Code != http.StatusBadRequest || invoked != 0 {
		t.Fatalf("oversized request = %d, invoke calls %d; want 400 and no invoke", w.Code, invoked)
	}
	exact := httptest.NewRequest(http.MethodPost, "/api/v1/mail/send", bytes.NewReader(make([]byte, 1<<20)))
	w = httptest.NewRecorder()
	c.Handler().ServeHTTP(w, exact)
	if w.Code != http.StatusOK || invoked != 1 {
		t.Fatalf("exact limit request = %d, invoke calls %d; want 200 and one invoke", w.Code, invoked)
	}
}

func TestHandlerConcurrentStructuredErrors(t *testing.T) {
	c := mailhost.NewClient(func(_ context.Context, _ string, in any, out any) error {
		req := in.(sdk.HTTPRequest)
		switch {
		case strings.HasSuffix(req.URI, "/large"):
			return &rpc.Error{Code: "mail_message_too_large", Message: "too large"}
		case strings.HasSuffix(req.URI, "/missing"):
			return &rpc.Error{Code: "mail_account_unknown", Message: "missing"}
		case strings.HasSuffix(req.URI, "/ok"):
			resp := out.(*sdk.HTTPResponse)
			resp.Code = http.StatusOK
			resp.Body = []byte("ok")
			return nil
		default:
			return statusError{status: http.StatusConflict, msg: "conflict"}
		}
	})
	type result struct {
		path   string
		status int
		code   string
	}
	const n = 32
	results := make(chan result, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			paths := []string{"/api/v1/mail/messages/a/1/large", "/api/v1/mail/messages/a/1/missing", "/api/v1/mail/messages/a/1/ok", "/api/v1/mail/messages/a/1/conflict"}
			path := paths[i%len(paths)]
			w := httptest.NewRecorder()
			c.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			var body map[string]string
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			results <- result{path: path, status: w.Code, code: body["code"]}
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent handler calls did not finish")
	}
	close(results)
	want := map[string]struct {
		status int
		code   string
	}{
		"/api/v1/mail/messages/a/1/large":    {http.StatusRequestEntityTooLarge, "mail_message_too_large"},
		"/api/v1/mail/messages/a/1/missing":  {http.StatusNotFound, "mail_account_unknown"},
		"/api/v1/mail/messages/a/1/ok":       {http.StatusOK, ""},
		"/api/v1/mail/messages/a/1/conflict": {http.StatusConflict, ""},
	}
	for r := range results {
		if w, ok := want[r.path]; !ok || r.status != w.status || r.code != w.code {
			t.Errorf("%s: got status=%d code=%q, want %+v", r.path, r.status, r.code, want[r.path])
		}
	}
}

func TestClientInvokeConcurrentCodes(t *testing.T) {
	c := mailhost.NewClient(func(_ context.Context, _ string, in any, _ any) error {
		code := fmt.Sprint(in)
		return &rpc.Error{Code: code, Message: "detail " + code}
	})
	const n = 24
	results := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code := "mail_message_too_large"
			if i%2 == 0 {
				code = "mail_account_unknown"
			}
			err := c.Invoke(context.Background(), "mail.message", code, nil)
			var c1 coded
			if !errors.As(err, &c1) || c1.Code() != code {
				results <- fmt.Errorf("invoke %d: %T %v, want code %q", i, err, err, code)
				return
			}
			want := http.StatusRequestEntityTooLarge
			if code == "mail_account_unknown" {
				want = http.StatusNotFound
			}
			if c1.HTTPStatus() != want {
				results <- fmt.Errorf("invoke %d: status %d, want %d", i, c1.HTTPStatus(), want)
				return
			}
			results <- nil
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent invoke calls did not finish")
	}
	close(results)
	for err := range results {
		if err != nil {
			t.Error(err)
		}
	}
}
