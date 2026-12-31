package feishubot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"pgregory.net/rapid"
)

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestPermanentTokenErrorsFailFast(t *testing.T) {
	permanentCodes := []int{10003, 10014, 20001, 99991660, 99991665}
	ops := []struct {
		name string
		call func(*Client) error
	}{
		{"bot_info", func(c *Client) error { _, err := c.BotInfo(context.Background()); return err }},
		{"send_keyed", func(c *Client) error {
			_, err := c.Send(context.Background(), "chat_id", "oc_synthetic", TypeText, TextContent("hi"), "uuid-1")
			return err
		}},
		{"send_unkeyed", func(c *Client) error {
			_, err := c.Send(context.Background(), "chat_id", "oc_synthetic", TypeText, TextContent("hi"), "")
			return err
		}},
	}

	for _, code := range permanentCodes {
		for _, op := range ops {
			t.Run(fmt.Sprintf("code_%d/%s", code, op.name), func(t *testing.T) {
				var tokenHits, apiHits, sleeps atomic.Int32
				var failToken atomic.Bool
				failToken.Store(true)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
						tokenHits.Add(1)
						if failToken.Load() {
							w.WriteHeader(http.StatusBadRequest)
							okJSON(w, map[string]any{"code": code, "msg": "synthetic permanent credential failure"})
							return
						}
						okJSON(w, map[string]any{"code": 0, "tenant_access_token": "tok_ok", "expire": 7200})
						return
					}
					apiHits.Add(1)
					okJSON(w, map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot"}, "data": map[string]any{"message_id": "om_1"}})
				}))
				defer srv.Close()

				prev := callSleep
				callSleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
				defer func() { callSleep = prev }()

				c := New("cli_synthetic", "secret_synthetic", srv.URL).WithHTTP(srv.Client())
				err := op.call(c)

				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Code != code || apiErr.Op != "token" {
					t.Fatalf("err = %v, want *APIError{Op: token, Code: %d}", err, code)
				}
				if tokenHits.Load() != 1 || apiHits.Load() != 0 || sleeps.Load() != 0 {
					t.Fatalf("tokenHits=%d apiHits=%d sleeps=%d, want 1/0/0", tokenHits.Load(), apiHits.Load(), sleeps.Load())
				}

				// Permanent credential failures must never trip the monthly quota pause.
				failToken.Store(false)
				if err := op.call(c); err != nil {
					var paused *QuotaPausedError
					if errors.As(err, &paused) {
						t.Fatalf("permanent token error %d unexpectedly tripped quota pause: %v", code, err)
					}
					t.Fatalf("follow-up call after recovery failed: %v", err)
				}
				if tokenHits.Load() != 2 || apiHits.Load() != 1 {
					t.Fatalf("after recovery tokenHits=%d apiHits=%d, want 2/1", tokenHits.Load(), apiHits.Load())
				}
			})
		}
	}

	// Refreshable token codes must never be classified as permanent credential errors.
	for _, refreshable := range []int{99991661, 99991663, 99991664} {
		if isPermanentTokenError(&APIError{Op: "token", Code: refreshable, Msg: "expired"}) {
			t.Fatalf("refreshable code %d must not be permanent", refreshable)
		}
	}
}

func TestTransientTokenErrorsRetry(t *testing.T) {
	cases := []struct {
		name  string
		write func(w http.ResponseWriter)
	}{
		{"http_502", func(w http.ResponseWriter) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}},
		{"http_429_non_json", func(w http.ResponseWriter) {
			http.Error(w, "too many requests", http.StatusTooManyRequests)
		}},
		{"feishu_99991400", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
			okJSON(w, map[string]any{"code": codeRateLimited, "msg": "frequency limit"})
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var tokenHits, apiHits, sleeps atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
					tokenHits.Add(1)
					tc.write(w)
					return
				}
				apiHits.Add(1)
				botInfoOK(w)
			}))
			defer srv.Close()

			prev := callSleep
			callSleep = func(context.Context, time.Duration) error { sleeps.Add(1); return nil }
			defer func() { callSleep = prev }()

			c := New("cli_synthetic", "secret_synthetic", srv.URL).WithHTTP(srv.Client())
			if _, err := c.BotInfo(context.Background()); err == nil {
				t.Fatal("expected error when all token attempts fail")
			}
			if tokenHits.Load() != callMaxAttempts || apiHits.Load() != 0 || sleeps.Load() != callMaxAttempts-1 {
				t.Fatalf("tokenHits=%d apiHits=%d sleeps=%d, want %d/0/%d",
					tokenHits.Load(), apiHits.Load(), sleeps.Load(), callMaxAttempts, callMaxAttempts-1)
			}
		})
	}
}

func TestNonToken20001NotMisclassified(t *testing.T) {
	t.Run("meeting_ended_20001", func(t *testing.T) {
		c, _, hits, tokens := retryAPIClient(t, func(w http.ResponseWriter, r *http.Request, _ *atomic.Int32) {
			okJSON(w, map[string]any{"code": codeMeetingEnded, "msg": "meeting has ended"})
		})
		slept := recordSleeps()

		page, err := c.BotEvents(context.Background(), "meeting_synthetic", "", 50)
		if !page.Ended || !errors.Is(err, larkmeetingwire.ErrMeetingEnded) {
			t.Fatalf("page=%+v err=%v, want Ended=true and ErrMeetingEnded", page, err)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Op != "bot events" || apiErr.Code != codeMeetingEnded {
			t.Fatalf("err=%v, want *APIError{Op: bot events, Code: 20001}", err)
		}
		if hits.Load() != 1 || tokens.Load() != 1 || len(*slept) != 0 {
			t.Fatalf("hits=%d tokens=%d sleeps=%v, want 1/1/0", hits.Load(), tokens.Load(), *slept)
		}
	})

	t.Run("transient_502_with_20001_body_still_retries", func(t *testing.T) {
		c, _, hits, tokens := retryAPIClient(t, func(w http.ResponseWriter, r *http.Request, n *atomic.Int32) {
			if n.Load() == 1 {
				w.WriteHeader(http.StatusBadGateway)
				okJSON(w, map[string]any{"code": codeMeetingEnded, "msg": "transient upstream"})
				return
			}
			okJSON(w, map[string]any{"code": 0, "data": map[string]any{"events": []any{}}})
		})
		slept := recordSleeps()

		if _, err := c.BotEvents(context.Background(), "meeting_synthetic", "", 50); err != nil {
			t.Fatalf("expected retry recovery on 502 with 20001 body, got %v", err)
		}
		if hits.Load() != 2 || tokens.Load() != 1 || len(*slept) != 1 {
			t.Fatalf("hits=%d tokens=%d sleeps=%v, want 2/1/1", hits.Load(), tokens.Load(), *slept)
		}
	})
}

func TestReactEmptyEmojiRejectsLocally(t *testing.T) {
	for _, emoji := range []string{"", "   ", "   \n\t ", "\r\n\t"} {
		t.Run(strconv.Quote(emoji), func(t *testing.T) {
			c, _, hits, tokens := retryAPIClient(t, func(w http.ResponseWriter, r *http.Request, _ *atomic.Int32) {
				t.Errorf("unexpected HTTP request for empty emoji %q: %s %s", emoji, r.Method, r.URL.Path)
				okJSON(w, map[string]any{"code": 0})
			})
			id, err := c.React(context.Background(), "om_synthetic", emoji)
			if id != "" {
				t.Fatalf("reaction id = %q, want empty", id)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Op != "react" || apiErr.Code != codeInvalidEmojiType {
				t.Fatalf("err = %v, want *APIError{Op: react, Code: 231001}", err)
			}
			if !strings.Contains(apiErr.Msg, "empty") || !strings.Contains(apiErr.Msg, "case-sensitive") || !strings.Contains(apiErr.Msg, "THUMBSUP") {
				t.Fatalf("msg = %q, want empty + case-sensitive + THUMBSUP guidance", apiErr.Msg)
			}
			if hits.Load() != 0 || tokens.Load() != 0 {
				t.Fatalf("hits=%d tokens=%d, want 0/0", hits.Load(), tokens.Load())
			}
		})
	}
}

func TestReactClassifies231001AndSanitizesEmoji(t *testing.T) {
	t.Run("sanitizes_control_chars_and_adds_case_hint", func(t *testing.T) {
		c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, r *http.Request, _ *atomic.Int32) {
			w.WriteHeader(http.StatusBadRequest)
			okJSON(w, map[string]any{"code": codeInvalidEmojiType, "msg": "invalid emoji_type"})
		})
		slept := recordSleeps()

		id, err := c.React(context.Background(), "om_synthetic", "thumbsup\r\ninjected")
		if id != "" {
			t.Fatalf("id = %q, want empty", id)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Op != "react" || apiErr.Code != codeInvalidEmojiType {
			t.Fatalf("err = %v, want *APIError{Op: react, Code: 231001}", err)
		}
		if strings.ContainsAny(err.Error(), "\r\n\t") {
			t.Fatalf("error %q still contains control whitespace", err.Error())
		}
		if !strings.Contains(apiErr.Msg, "thumbsupinjected") || !strings.Contains(apiErr.Msg, "case-sensitive") || !strings.Contains(apiErr.Msg, "THUMBSUP") {
			t.Fatalf("msg = %q, want sanitized emoji and case-sensitive THUMBSUP hint", apiErr.Msg)
		}
		if hits.Load() != 1 || len(*slept) != 0 {
			t.Fatalf("hits=%d sleeps=%v, want 1/0", hits.Load(), *slept)
		}
	})

	t.Run("preserves_http_status_wrapper", func(t *testing.T) {
		orig := NewHTTPStatusError("react", http.StatusInternalServerError, &APIError{
			Op:   "react",
			Code: codeInvalidEmojiType,
			Msg:  "invalid emoji_type",
		})
		got := classifyReactionError("thumbsup\x00\n", orig)
		var httpErr *HTTPStatusError
		var apiErr *APIError
		if !errors.As(got, &httpErr) || httpErr.HTTPStatus() != http.StatusInternalServerError {
			t.Fatalf("got = %v, lost HTTPStatusError(500)", got)
		}
		if !errors.As(got, &apiErr) || apiErr.Code != codeInvalidEmojiType || apiErr.Op != "react" {
			t.Fatalf("got = %v, lost APIError(231001)", got)
		}
		if !strings.Contains(apiErr.Msg, "thumbsup") || !strings.Contains(apiErr.Msg, "case-sensitive") {
			t.Fatalf("msg = %q, want sanitized emoji and case-sensitivity hint", apiErr.Msg)
		}
	})

	t.Run("preserves_non_231001_errors_unchanged", func(t *testing.T) {
		otherAPI := &APIError{Op: "react", Code: 230002, Msg: "bot not in chat"}
		if got := classifyReactionError("OK", otherAPI); got != otherAPI {
			t.Fatalf("got = %v, want exact original %v", got, otherAPI)
		}
		plain := errors.New("network reset")
		if got := classifyReactionError("OK", plain); got != plain {
			t.Fatalf("got = %v, want exact original %v", got, plain)
		}
		if got := classifyReactionError("OK", nil); got != nil {
			t.Fatalf("got = %v, want nil", got)
		}
	})

	t.Run("valid_emoji_succeeds", func(t *testing.T) {
		c, _, hits, _ := retryAPIClient(t, func(w http.ResponseWriter, r *http.Request, _ *atomic.Int32) {
			okJSON(w, map[string]any{"code": 0, "data": map[string]any{"reaction_id": "react_1"}})
		})
		id, err := c.React(context.Background(), "om_synthetic", "THUMBSUP")
		if err != nil || id != "react_1" || hits.Load() != 1 {
			t.Fatalf("id=%q err=%v hits=%d", id, err, hits.Load())
		}
	})
}

func TestRapidTokenRetryPolicy(t *testing.T) {
	permanentCodes := []int{10003, 10014, 20001, 99991660, 99991665}
	permanentStatuses := []int{http.StatusOK, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}
	transientKinds := []string{"http_500", "http_502", "http_503", "http_429", "code_99991400", "net_err"}

	prev := callSleep
	t.Cleanup(func() { callSleep = prev })

	rapid.Check(t, func(rt *rapid.T) {
		var tokenHits, apiHits, sleeps atomic.Int32
		callSleep = func(context.Context, time.Duration) error {
			sleeps.Add(1)
			return nil
		}

		isPermanent := rapid.Bool().Draw(rt, "isPermanent")
		opKind := rapid.IntRange(0, 2).Draw(rt, "opKind")

		var permCode, permStatus int
		var transKind string
		if isPermanent {
			permCode = rapid.SampledFrom(permanentCodes).Draw(rt, "permCode")
			permStatus = rapid.SampledFrom(permanentStatuses).Draw(rt, "permStatus")
		} else {
			transKind = rapid.SampledFrom(transientKinds).Draw(rt, "transKind")
		}

		c := New("cli_synthetic", "secret_synthetic", "https://open.example.invalid").WithHTTP(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
					tokenHits.Add(1)
					if isPermanent {
						return jsonResponse(permStatus, fmt.Sprintf(`{"code":%d,"msg":"permanent failure"}`, permCode)), nil
					}
					switch transKind {
					case "http_500":
						return jsonResponse(http.StatusInternalServerError, "internal server error"), nil
					case "http_502":
						return jsonResponse(http.StatusBadGateway, "bad gateway"), nil
					case "http_503":
						return jsonResponse(http.StatusServiceUnavailable, "service unavailable"), nil
					case "http_429":
						return jsonResponse(http.StatusTooManyRequests, "too many requests"), nil
					case "code_99991400":
						return jsonResponse(http.StatusTooManyRequests, `{"code":99991400,"msg":"frequency limit"}`), nil
					default:
						return nil, errors.New("synthetic dial timeout")
					}
				}
				apiHits.Add(1)
				return jsonResponse(http.StatusOK, `{"code":0}`), nil
			}),
		})

		var err error
		switch opKind {
		case 0:
			_, err = c.BotInfo(context.Background())
		case 1:
			_, err = c.Send(context.Background(), "chat_id", "oc_synthetic", TypeText, TextContent("hi"), "uuid-1")
		default:
			_, err = c.Send(context.Background(), "chat_id", "oc_synthetic", TypeText, TextContent("hi"), "")
		}

		if err == nil {
			rt.Fatal("expected error from failing token endpoint")
		}
		if apiHits.Load() != 0 {
			rt.Fatalf("apiHits = %d, want 0 when token fetch fails", apiHits.Load())
		}
		if _, allowErr := c.quota().Allow(); allowErr != nil {
			rt.Fatalf("token failure tripped monthly quota pause: %v", allowErr)
		}

		if isPermanent {
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Code != permCode {
				rt.Fatalf("err = %v, want *APIError with code %d", err, permCode)
			}
			if tokenHits.Load() != 1 || sleeps.Load() != 0 {
				rt.Fatalf("permanent code %d: tokenHits=%d sleeps=%d, want 1/0", permCode, tokenHits.Load(), sleeps.Load())
			}
		} else {
			if tokenHits.Load() != callMaxAttempts || sleeps.Load() != callMaxAttempts-1 {
				rt.Fatalf("transient %s: tokenHits=%d sleeps=%d, want %d/%d",
					transKind, tokenHits.Load(), sleeps.Load(), callMaxAttempts, callMaxAttempts-1)
			}
		}
	})
}

func TestRapidSanitizeAndClassifyReactionError(t *testing.T) {
	controlPieces := []string{"\r", "\n", "\r\n", "\t", "\x00", "\x07", "\x1f", "\x7f", "\u0085", "\u2028", "\u2029"}
	normalPieces := []string{"a", "Z", "_", "0", " ", "👍", "中", "\"", "\\", "THUMBSUP", "thumbsup"}

	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 500).Draw(rt, "count")
		var sb strings.Builder
		for i := range count {
			if rapid.Bool().Draw(rt, fmt.Sprintf("ctrl_%d", i)) {
				sb.WriteString(rapid.SampledFrom(controlPieces).Draw(rt, fmt.Sprintf("c_%d", i)))
			} else {
				sb.WriteString(rapid.SampledFrom(normalPieces).Draw(rt, fmt.Sprintf("n_%d", i)))
			}
		}
		if rapid.Bool().Draw(rt, "injectBadUTF8") {
			sb.WriteString("\xff\xfe")
		}
		raw := sb.String()

		got := sanitizeEmojiType(raw)
		if !utf8.ValidString(got) {
			rt.Fatalf("sanitizeEmojiType output is not valid UTF-8: %q", got)
		}
		if n := utf8.RuneCountInString(got); n > maxEmojiTypeRunes {
			rt.Fatalf("sanitizeEmojiType rune count = %d > %d", n, maxEmojiTypeRunes)
		}
		if got != strings.TrimSpace(got) {
			rt.Fatalf("sanitizeEmojiType output %q has untrimmed outer whitespace", got)
		}
		for _, r := range got {
			if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				rt.Fatalf("sanitizeEmojiType output %q retained control/separator rune %U", got, r)
			}
		}

		baseErr := &APIError{Op: "react", Code: codeInvalidEmojiType, Msg: "raw server msg"}
		var orig error = baseErr
		wrapHTTP := rapid.Bool().Draw(rt, "wrapHTTP")
		if wrapHTTP {
			orig = NewHTTPStatusError("react", http.StatusInternalServerError, baseErr)
		}
		classified := classifyReactionError(raw, orig)
		var apiErr *APIError
		if !errors.As(classified, &apiErr) || apiErr.Code != codeInvalidEmojiType || apiErr.Op != "react" {
			rt.Fatalf("classifyReactionError lost APIError(231001): %v", classified)
		}
		if wrapHTTP {
			var httpErr *HTTPStatusError
			if !errors.As(classified, &httpErr) || httpErr.HTTPStatus() != http.StatusInternalServerError {
				rt.Fatalf("classifyReactionError lost HTTPStatusError(500): %v", classified)
			}
		}
		errText := classified.Error()
		if !utf8.ValidString(errText) {
			rt.Fatalf("classified error is not valid UTF-8: %q", errText)
		}
		for _, r := range errText {
			if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				rt.Fatalf("classified error %q contains control/separator rune %U", errText, r)
			}
		}
		if !strings.Contains(errText, "case-sensitive") || !strings.Contains(errText, "THUMBSUP") {
			rt.Fatalf("classified error %q missing case-sensitivity guidance", errText)
		}

		otherCode := rapid.Int().Filter(func(c int) bool { return c != codeInvalidEmojiType }).Draw(rt, "otherCode")
		otherErr := &APIError{Op: "react", Code: otherCode, Msg: "other"}
		if unchanged := classifyReactionError(raw, otherErr); unchanged != otherErr {
			rt.Fatalf("classifyReactionError altered non-231001 error %v -> %v", otherErr, unchanged)
		}
	})
}
