package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFailureErrorRedactsCredentials(t *testing.T) {
	err := &failure{
		service: serviceTTS,
		kind:    failNetwork,
		err: errors.New(`Post "https://user:hunter2@proxy.example:8080/v1": ` +
			`Authorization: Bearer sk-abcdef0123456789 token=tok_987654321`),
	}
	got := err.Error()
	for _, secret := range []string{"hunter2", "sk-abcdef0123456789", "tok_987654321"} {
		if strings.Contains(got, secret) {
			t.Fatalf("failure.Error leaked %q: %s", secret, got)
		}
	}
}

func TestTranscribeNetworkErrorDoesNotLeakURLUserInfo(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	pcm := make([]byte, bytesPerSec/2)
	_, err = transcribeWAV(t.Context(), &http.Client{}, "http://user:hunter2@"+addr+"/asr", "sk-test", pcm, 0)
	if err == nil {
		t.Fatal("expected connection error")
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "user:") {
		t.Fatalf("network error leaked URL userinfo: %v", err)
	}
}

func TestRedactionPreservesMultibyteOffsets(t *testing.T) {
	// U+0130 lowercases to a three-byte sequence; an index shift from a
	// lowercased copy would corrupt the prefix or miss the secret.
	prefix := "İx"
	in := prefix + " Authorization: Bearer sk-secret-123"
	out := redactSecrets(in, "")
	if strings.Contains(out, "sk-secret-123") {
		t.Fatalf("secret survived: %q", out)
	}
	if !strings.HasPrefix(out, prefix) {
		t.Fatalf("multibyte prefix corrupted: %q", out)
	}
}

func TestRedactHeaderSchemesAndAssignments(t *testing.T) {
	cases := map[string]string{
		"Authorization: Bearer abc.def-ghi":       "abc.def-ghi",
		"Proxy-Authorization: Basic dXNlcjpwYXNz": "dXNlcjpwYXNz",
		"X-Api-Key: 9f8e7d6c5b4a":                 "9f8e7d6c5b4a",
		"api_key=secretvalue123":                  "secretvalue123",
		`https://user:p%40ss@host.example/x`:      "p%40ss",
	}
	for in, secret := range cases {
		out := redactSecrets(in, "")
		if strings.Contains(out, secret) {
			t.Fatalf("secret %q survived in %q", secret, out)
		}
	}
}

func TestValidSecretRejectsWhitespaceControlAndBidi(t *testing.T) {
	for _, bad := range []string{
		"sk-ok with space", "sk-ok\t", "sk-ok\nX: y", "sk-ok\x00",
		"sk-ok\u061c", "sk-ok\u202c", "sk-" + strings.Repeat("a", maxSecretBytes+1),
	} {
		if validSecret(bad) {
			t.Fatalf("invalid secret accepted: %q", bad)
		}
	}
	for _, good := range []string{"", "sk-abc123", "sk-ABC_123-xyz"} {
		if !validSecret(good) {
			t.Fatalf("valid secret rejected: %q", good)
		}
	}
}

func TestCloseResponseBodyIsNilSafeAndClosesOnce(t *testing.T) {
	closes := atomic.Int32{}
	body := &redirectCloseBody{ReadCloser: io.NopCloser(strings.NewReader("x")), closes: &closes}
	closeResponseBody(&http.Response{Body: body})
	if closes.Load() != 1 {
		t.Fatalf("closes=%d, want 1", closes.Load())
	}
	closeResponseBody(nil)
	closeResponseBody(&http.Response{})
}

func TestRedactSecretsClosesBlindSpots(t *testing.T) {
	t.Run("URL passwords with parens/brackets and malformed authority overlap", func(t *testing.T) {
		cases := map[string]string{
			`Post "https://user:p)ss@proxy.example:8080/v1"`:          "p)ss",
			`Post "https://user:p]ss@proxy.example:8080/v1"`:          "p]ss",
			`proxy(https://user:p)ss@proxy.example:8080/v1)`:          "p)ss",
			`https://host]https://user:overlap_secret@proxy.example/`: "overlap_secret",
		}
		for in, secret := range cases {
			out := redactSecrets(in, "")
			if strings.Contains(out, secret) {
				t.Errorf("input %q leaked %q in %q", in, secret, out)
			}
		}
	})

	t.Run("query credentials and nested query URLs preserve non-secret params", func(t *testing.T) {
		cases := []struct {
			in     string
			secret string
			keep   string
		}{
			{"https://api.example/v1?key=qsec123&mode=live", "qsec123", "mode=live"},
			{"https://api.example/v1?api_key=aksec123&ok=1", "aksec123", "ok=1"},
			{"https://api.example/v1?signature=sigsec123&id=9", "sigsec123", "id=9"},
			{"https://api.example/v1?next=https://x.example?key=nestedsec123&keep=yes", "nestedsec123", "keep=yes"},
		}
		for _, tc := range cases {
			out := redactSecrets(tc.in, "")
			if strings.Contains(out, tc.secret) {
				t.Errorf("input %q leaked %q in %q", tc.in, tc.secret, out)
			}
			if !strings.Contains(out, tc.keep) {
				t.Errorf("input %q lost non-secret %q in %q", tc.in, tc.keep, out)
			}
		}
	})

	t.Run("quoted keys/values, JSON, env names, bare Basic and auth schemes", func(t *testing.T) {
		cases := map[string]string{
			`{"api_key":"jsonsec123"}`:                              "jsonsec123",
			`{"password": "pwsec123"}`:                              "pwsec123",
			`api_key="quotedsec123"`:                                "quotedsec123",
			`Authorization: "Bearer qtok123"`:                       "qtok123",
			`"Authorization" : "Basic dXNlcjpwYXNz"`:                "dXNlcjpwYXNz",
			`DEEPSEEK_API_KEY=envsec123`:                            "envsec123",
			`proxy rejected Basic dXNlcjpwYXNz`:                     "dXNlcjpwYXNz",
			`Authorization: Token toksec123`:                        "toksec123",
			`Authorization: Digest username="u", response="digsec"`: "digsec",
			`Authorization: OAuth oauth_token="osecret"`:            "osecret",
			`Authorization: CustomV2 csec123`:                       "csec123",
			`Authorization: Basic   dXNlcjpwYXNz`:                   "dXNlcjpwYXNz",
		}
		for in, secret := range cases {
			out := redactSecrets(in, "")
			if strings.Contains(out, secret) {
				t.Errorf("input %q leaked %q in %q", in, secret, out)
			}
		}
		// Ordinary prose containing "basically" must not be corrupted.
		if got := redactSecrets("basically fine", ""); got != "basically fine" {
			t.Errorf("ordinary word corrupted: %q", got)
		}
		// Already-redacted markers and compound names must stay idempotent without trailing ']'.
		for _, tc := range []struct {
			in, tok, want string
		}{
			{"Authorization: Bearer sk-abc123", "sk-abc123", "Authorization: Bearer [REDACTED]"},
			{"access_token=tok123&ok=1", "", "access_token=[REDACTED]&ok=1"},
			{"Authorization: Bearer [REDACTED]leaked_suffix", "", "Authorization: Bearer [REDACTED]"},
		} {
			if got := redactSecrets(tc.in, tc.tok); got != tc.want {
				t.Errorf("redactSecrets(%q, %q) = %q, want %q", tc.in, tc.tok, got, tc.want)
			}
		}
	})

	t.Run("path-escaped token and proxy env password", func(t *testing.T) {
		tok := "custom+tok/abc=1"
		escaped := url.PathEscape(tok)
		if out := redactSecrets("path /v1/"+escaped+"/err", tok); strings.Contains(out, escaped) {
			t.Errorf("path-escaped token leaked: %q", out)
		}
		t.Setenv("HTTPS_PROXY", "http://proxyuser:envProxyPass99@127.0.0.1:8080")
		if out := redactSecrets("proxy failed with envProxyPass99", ""); strings.Contains(out, "envProxyPass99") {
			t.Errorf("HTTPS_PROXY password leaked: %q", out)
		}
	})

	t.Run("non-sk candidate key does not leak in checkSettings logs or upstream errors", func(t *testing.T) {
		origTTS := deepSeekTTSURL
		origASR := deepSeekASRURL
		t.Cleanup(func() {
			deepSeekTTSURL = origTTS
			deepSeekASRURL = origASR
		})

		const customKey = "opaque_candidate_key_98765"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"rejected ` + customKey + `"}}`))
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"
		deepSeekASRURL = srv.URL + "/v1/tools/asr"

		var logBuf bytes.Buffer
		pl := newPlugin(settingsForm{}, "active-different-key", "en", log.New(&logBuf, "", 0))
		res := pl.checkSettings(t.Context(), settingsForm{}, customKey, srv.Client())
		if res.Ok {
			t.Fatal("expected checkSettings failure")
		}
		if strings.Contains(logBuf.String(), customKey) {
			t.Fatalf("checkSettings log leaked candidate key: %q", logBuf.String())
		}
		_, err := transcribeWAV(t.Context(), srv.Client(), deepSeekASRURL, customKey, make([]byte, bytesPerSec/2), 0)
		if err == nil || strings.Contains(err.Error(), customKey) {
			t.Fatalf("transcribeWAV error leaked request key: %v", err)
		}
		err = synthesize(t.Context(), srv.Client(), deepSeekTTSURL, customKey, voiceStella, "hi", func(int, []byte) error { return nil })
		if err == nil || strings.Contains(err.Error(), customKey) {
			t.Fatalf("synthesize error leaked request key: %v", err)
		}
	})

	t.Run("validSecret rejects C1 control characters", func(t *testing.T) {
		if validSecret("sk-ok\u009b31m") {
			t.Fatal("validSecret accepted C1 CSI control character")
		}
	})
}

func TestRedactQueryBracketIdempotencyAndSuffixes(t *testing.T) {
	t.Run("idempotent on bracketed query placeholders and wrapped URLs", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			tok  string
			want string
		}{
			{"https://example.com/v1?token=[REDACTED]", "", "https://example.com/v1?token=[REDACTED]"},
			{"https://example.com/v1?token=[REDACTED]&ok=1", "", "https://example.com/v1?token=[REDACTED]&ok=1"},
			{"https://example.com/v1?signature=[REDACTED]&ok=1", "", "https://example.com/v1?signature=[REDACTED]&ok=1"},
			{"https://example.com/v1?key=[REDACTED]", "", "https://example.com/v1?key=[REDACTED]"},
			{"https://example.com/v1?token=abc[1]def&id=9", "", "https://example.com/v1?token=[REDACTED]&id=9"},
			{"https://example.com/v1?signature=abc[1]def&id=9", "", "https://example.com/v1?signature=[REDACTED]&id=9"},
			{"https://example.com/v1?token=[a]b&id=9", "", "https://example.com/v1?token=[REDACTED]&id=9"},
			{"[https://example.com/v1?token=abc[1]def]", "", "[https://example.com/v1?token=[REDACTED]]"},
			{"[https://example.com/v1?token=secret], retry", "", "[https://example.com/v1?token=[REDACTED]], retry"},
			{"[https://example.com/v1?token=secret]: 401", "", "[https://example.com/v1?token=[REDACTED]]: 401"},
			{"[https://example.com/v1?token=secret]#frag", "", "[https://example.com/v1?token=[REDACTED]]#frag"},
			{"https://example.com/v1?api_key=part_suffix&id=9", "part", "https://example.com/v1?api_key=[REDACTED]&id=9"},
		} {
			first := redactSecrets(tc.in, tc.tok)
			if first != tc.want {
				t.Errorf("redactSecrets(%q, %q) = %q, want %q", tc.in, tc.tok, first, tc.want)
			}
			second := redactSecrets(first, tc.tok)
			if second != first {
				t.Errorf("redactSecrets not idempotent on %q: first=%q second=%q", tc.in, first, second)
			}
		}
		if got := redactQuerySecrets("https://example.com/v1?token=[REDACTED]"); got != "https://example.com/v1?token=[REDACTED]" {
			t.Errorf("redactQuerySecrets not idempotent: %q", got)
		}
	})
}

func TestRedactQueryLiteralParenAndUnmatchedBracket(t *testing.T) {
	cases := []struct {
		in     string
		secret string
		want   string
	}{
		{"https://example.com/v1?signature=abc)def&id=9", "def", "https://example.com/v1?signature=[REDACTED]&id=9"},
		{"https://example.com/v1?token=abc]def&id=9", "def", "https://example.com/v1?token=[REDACTED]&id=9"},
		{"https://example.com/v1?token=abc))def&id=9", "def", "https://example.com/v1?token=[REDACTED]&id=9"},
		{"https://example.com/v1?token=abc)def", "def", "https://example.com/v1?token=[REDACTED]"},
		{"https://example.com/v1?token=abc)&id=9", "abc)", "https://example.com/v1?token=[REDACTED]&id=9"},
		{"(https://example.com/v1?token=secret)", "secret", "(https://example.com/v1?token=[REDACTED])"},
		{"(https://example.com/v1?token=abc)def)", "def", "(https://example.com/v1?token=[REDACTED])"},
		{"(https://example.com/v1?token=secret), retry", "secret", "(https://example.com/v1?token=[REDACTED]), retry"},
	}
	for _, tc := range cases {
		first := redactSecrets(tc.in, "")
		if strings.Contains(first, tc.secret) {
			t.Errorf("redactSecrets(%q) leaked %q in %q", tc.in, tc.secret, first)
		}
		if first != tc.want {
			t.Errorf("redactSecrets(%q) = %q, want %q", tc.in, first, tc.want)
		}
		if second := redactSecrets(first, ""); second != first {
			t.Errorf("redactSecrets not idempotent on %q: first=%q second=%q", tc.in, first, second)
		}
	}
}

func TestRedactLowercaseCustomAuthSchemes(t *testing.T) {
	cases := []struct {
		in     string
		secret string
		keep   string
	}{
		{"Authorization: hmac cred_secret_123", "cred_secret_123", ""},
		{"Authorization: custom tok_secret_456", "tok_secret_456", ""},
		{"Authorization: hmac key=abc, sig=sig_secret_789", "sig_secret_789", ""},
		{"Proxy-Authorization: hawk cred_proxy_999", "cred_proxy_999", ""},
		{"Authorization: hmac\tcred_tab_321", "cred_tab_321", ""},
		{"Authorization: hmac cred_line_111\nX-Trace: keep-this", "cred_line_111", "\nX-Trace: keep-this"},
		{`{"Authorization": "hmac json_cred_222", "ok": true}`, "json_cred_222", `"ok": true`},
	}
	for _, tc := range cases {
		first := redactSecrets(tc.in, "")
		if strings.Contains(first, tc.secret) {
			t.Errorf("redactSecrets(%q) leaked %q in %q", tc.in, tc.secret, first)
		}
		if tc.keep != "" && !strings.Contains(first, tc.keep) {
			t.Errorf("redactSecrets(%q) lost %q in %q", tc.in, tc.keep, first)
		}
		if second := redactSecrets(first, ""); second != first {
			t.Errorf("redactSecrets not idempotent on %q: first=%q second=%q", tc.in, first, second)
		}
	}

	for _, prose := range []string{
		"basically fine",
		"hmac verification failed",
		"authorization failed for request",
		"custom scheme rejected",
	} {
		if got := redactSecrets(prose, ""); got != prose {
			t.Errorf("ordinary prose corrupted: redactSecrets(%q) = %q", prose, got)
		}
	}
}

func TestScrubErrorOrderPreventsDelimiterKeyTailLeak(t *testing.T) {
	sentinel := errors.New("upstream rejected")

	t.Run("failure.msg and failure.err with delimiter-bearing keys", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
			key  string
			tail string
		}{
			{
				name: "query ampersand in msg",
				err: &failure{
					service: serviceASR,
					kind:    failForbidden,
					status:  http.StatusUnauthorized,
					msg:     "GET https://example.com/v1?api_key=abc&tail_leak_1",
				},
				key:  "abc&tail_leak_1",
				tail: "tail_leak_1",
			},
			{
				name: "query ampersand in wrapped err",
				err: &failure{
					service: serviceTTS,
					kind:    failNetwork,
					err:     fmt.Errorf("Post %q: %w", "https://example.com/v1?api_key=abc&tail_leak_2", sentinel),
				},
				key:  "abc&tail_leak_2",
				tail: "tail_leak_2",
			},
			{
				name: "sk key with ampersand",
				err: &failure{
					service: serviceASR,
					kind:    failForbidden,
					status:  http.StatusUnauthorized,
					msg:     "Bearer sk-abc&tail_leak_3 rejected",
				},
				key:  "sk-abc&tail_leak_3",
				tail: "tail_leak_3",
			},
			{
				name: "bearer key with comma",
				err: &failure{
					service: serviceASR,
					kind:    failForbidden,
					status:  http.StatusUnauthorized,
					msg:     "Authorization: Bearer abc,tail_leak_4",
				},
				key:  "abc,tail_leak_4",
				tail: "tail_leak_4",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				scrubbed := scrubError(tc.err, tc.key)
				if scrubbed == nil {
					t.Fatal("scrubError returned nil")
				}
				got := scrubbed.Error()
				if strings.Contains(got, tc.key) || strings.Contains(got, tc.tail) {
					t.Fatalf("scrubError leaked secret tail %q in %q", tc.tail, got)
				}
				var f *failure
				if !errors.As(scrubbed, &f) {
					t.Fatalf("scrubError broke errors.As(*failure): %T", scrubbed)
				}
				if tc.name == "query ampersand in wrapped err" && !errors.Is(scrubbed, sentinel) {
					t.Fatal("scrubError broke errors.Is unwrap chain")
				}
			})
		}
	})

	t.Run("redactErrorWith scrubs all keys before generic redaction and preserves earlier scrubs", func(t *testing.T) {
		const key = "abc&tail_leak_5"
		pl := newPlugin(settingsForm{}, key, "en", nil)
		f := &failure{
			service: serviceASR,
			kind:    failForbidden,
			status:  http.StatusUnauthorized,
			msg:     "https://example.com/v1?api_key=" + key,
		}
		got := pl.redactErrorWith(f, "other_candidate")
		if strings.Contains(got, "tail_leak_5") {
			t.Fatalf("redactErrorWith leaked tail: %q", got)
		}

		scrubbed := scrubError(f, key)
		otherPlugin := newPlugin(settingsForm{}, "different_active_key", "en", nil)
		reScrubbed := otherPlugin.redactErrorWith(scrubbed, "yet_another_key")
		if strings.Contains(reScrubbed, "tail_leak_5") {
			t.Fatalf("re-scrubbing already redactedError re-exposed secret tail: %q", reScrubbed)
		}
	})

	t.Run("end-to-end transcribeWAV and synthesize with delimiter-bearing key", func(t *testing.T) {
		const key = "abc&tail_e2e_6"
		encoded := url.QueryEscape(key)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"https://example.com/v1?api_key=` + key + ` encoded=` + encoded + `"}}`))
		}))
		defer srv.Close()

		_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL+"/asr", key, make([]byte, bytesPerSec/2), 0)
		if err == nil {
			t.Fatal("expected transcribeWAV error")
		}
		if strings.Contains(err.Error(), "tail_e2e_6") || strings.Contains(err.Error(), encoded) {
			t.Fatalf("transcribeWAV leaked delimiter key tail: %v", err)
		}

		err = synthesize(t.Context(), srv.Client(), srv.URL+"/tts", key, voiceStella, "hi", func(int, []byte) error { return nil })
		if err == nil {
			t.Fatal("expected synthesize error")
		}
		if strings.Contains(err.Error(), "tail_e2e_6") || strings.Contains(err.Error(), encoded) {
			t.Fatalf("synthesize leaked delimiter key tail: %v", err)
		}
	})
}

func TestUpstreamErrorRedactsBefore200RuneCut(t *testing.T) {
	const (
		key         = "abc&tail_cut_secret_99"
		leakedSlice = "tail_cut"
	)
	// Place key so "abc&tail_cut" sits inside the first 200 runes while "_secret_99"
	// falls past rune 200: 156 + len("https://example.com/v1?api_key=") (31) = 187,
	// so rune 200 lands right inside "_secret_99" after "abc&tail_cut".
	urlPrefix := strings.Repeat("p", 156) + "https://example.com/v1?api_key=" + key
	plainKeyPrefix := strings.Repeat("q", 192) + key

	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
		wantSubstr  []string
	}{
		{
			name:        "401 json nested error message straddling 200-rune cut",
			status:      http.StatusUnauthorized,
			contentType: "application/json",
			body:        fmt.Sprintf(`{"error":{"message":%q}}`, urlPrefix),
			wantSubstr:  []string{key, leakedSlice, "&tail_cut"},
		},
		{
			name:        "500 plain text error straddling 200-rune cut",
			status:      http.StatusInternalServerError,
			contentType: "text/plain",
			body:        urlPrefix,
			wantSubstr:  []string{key, leakedSlice, "&tail_cut"},
		},
		{
			name:        "403 json plain error string with opaque key straddling 200-rune cut",
			status:      http.StatusForbidden,
			contentType: "application/json",
			body:        fmt.Sprintf(`{"error":%q}`, plainKeyPrefix),
			wantSubstr:  []string{key, "abc&tail"},
		},
		{
			name:        "200 json error envelope straddling 200-rune cut",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        fmt.Sprintf(`{"error":{"code":401,"message":%q}}`, urlPrefix),
			wantSubstr:  []string{key, leakedSlice, "&tail_cut"},
		},
		{
			name:        "200 html proxy page straddling 200-rune cut",
			status:      http.StatusOK,
			contentType: "text/html",
			body:        "<html>" + strings.Repeat("p", 150) + "https://example.com/v1?api_key=" + key + "</html>",
			wantSubstr:  []string{key, leakedSlice, "&tail_cut"},
		},
		{
			name:        "401 json detail with query-escaped key straddling 200-rune cut",
			status:      http.StatusUnauthorized,
			contentType: "application/json",
			body:        fmt.Sprintf(`{"detail":%q}`, strings.Repeat("r", 190)+url.QueryEscape(key)),
			wantSubstr:  []string{url.QueryEscape(key), "abc%26ta"},
		},
	}

	pl := newPlugin(settingsForm{}, key, "en", nil)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			// Skip HTML 200 for ASR (decode error does not echo HTML body); test all others on ASR.
			if !(tc.status == http.StatusOK && tc.contentType == "text/html") {
				_, asrErr := transcribeWAV(t.Context(), srv.Client(), srv.URL+"/asr", key, make([]byte, bytesPerSec/2), 0)
				if asrErr == nil {
					t.Fatal("expected transcribeWAV error")
				}
				for _, got := range []string{asrErr.Error(), pl.redactErrorWith(asrErr, key), pl.clientMessageWith(asrErr, key)} {
					for _, forbidden := range tc.wantSubstr {
						if strings.Contains(got, forbidden) {
							t.Fatalf("ASR error leaked %q across 200-rune boundary: %q", forbidden, got)
						}
					}
				}
			}

			ttsErr := synthesize(t.Context(), srv.Client(), srv.URL+"/tts", key, voiceStella, "hi", func(int, []byte) error { return nil })
			if ttsErr == nil {
				t.Fatal("expected synthesize error")
			}
			for _, got := range []string{ttsErr.Error(), pl.redactErrorWith(ttsErr, key), pl.clientMessageWith(ttsErr, key)} {
				for _, forbidden := range tc.wantSubstr {
					if strings.Contains(got, forbidden) {
						t.Fatalf("TTS error leaked %q across 200-rune boundary: %q", forbidden, got)
					}
				}
			}
		})
	}

	t.Run("failure.msg URL userinfo straddling 200-rune cut does not leak password prefix", func(t *testing.T) {
		f := &failure{
			service: serviceTTS,
			kind:    failNetwork,
			msg:     strings.Repeat("u", 176) + "https://user:supersecretpass99@198.51.100.40/v1",
		}
		got := f.Error()
		if strings.Contains(got, "supersec") {
			t.Fatalf("failure.Error leaked truncated URL password prefix: %q", got)
		}
	})
}

func TestUpstreamErrorClassifiesBeforeRedaction(t *testing.T) {
	const (
		key         = "abc&tail_cut_secret_99"
		leakedSlice = "tail_cut"
	)
	// Keep the auth phrase inside the extracted message while the delimiter-bearing
	// key straddles the 200-rune cutoff (len("Basic authentication failed: ") = 29,
	// 29 + 127 + len("https://example.com/v1?api_key=") (31) = 187).
	straddleAuthMsg := "Basic authentication failed: " + strings.Repeat("p", 127) + "https://example.com/v1?api_key=" + key

	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
		testASR     bool
		testTTS     bool
		wantRedacts []string
		forbid      []string
	}{
		{
			name:        "400 json Basic authentication failed",
			status:      http.StatusBadRequest,
			contentType: "application/json",
			body:        `{"error":{"message":"Basic authentication failed"}}`,
			testASR:     true,
			testTTS:     true,
			wantRedacts: []string{"Basic [REDACTED] failed"},
			forbid:      []string{"Basic authentication", key},
		},
		{
			name:        "407 plain Bearer unauthorized",
			status:      http.StatusProxyAuthRequired,
			contentType: "text/plain",
			body:        "Bearer unauthorized",
			testASR:     true,
			testTTS:     true,
			wantRedacts: []string{"Bearer [REDACTED]"},
			forbid:      []string{"Bearer unauthorized", key},
		},
		{
			name:        "200 json error envelope Basic authentication failed",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"error":{"message":"Basic authentication failed"}}`,
			testASR:     true,
			testTTS:     true,
			wantRedacts: []string{"Basic [REDACTED] failed"},
			forbid:      []string{"Basic authentication", key},
		},
		{
			name:        "200 json missing text Bearer unauthorized",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"message":"Bearer unauthorized"}`,
			testASR:     true,
			testTTS:     true,
			wantRedacts: []string{"Bearer [REDACTED]"},
			forbid:      []string{"Bearer unauthorized", key},
		},
		{
			name:        "200 json error fallback errRaw Basic authentication failed",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        `{"error":{"detail":"Basic authentication failed"},"message":"   "}`,
			testASR:     true,
			testTTS:     false,
			wantRedacts: []string{"Basic [REDACTED] failed"},
			forbid:      []string{"Basic authentication", key},
		},
		{
			name:        "200 plain text Bearer unauthorized on TTS",
			status:      http.StatusOK,
			contentType: "text/plain",
			body:        "Bearer unauthorized",
			testASR:     false,
			testTTS:     true,
			wantRedacts: []string{"Bearer [REDACTED]"},
			forbid:      []string{"Bearer unauthorized", key},
		},
		{
			name:        "400 json Basic authentication failed with straddling delimiter key",
			status:      http.StatusBadRequest,
			contentType: "application/json",
			body:        fmt.Sprintf(`{"error":{"message":%q}}`, straddleAuthMsg),
			testASR:     true,
			testTTS:     true,
			wantRedacts: []string{"Basic [REDACTED] failed"},
			forbid:      []string{"Basic authentication", key, leakedSlice, "&tail_cut"},
		},
		{
			name:        "200 json envelope Basic authentication failed with straddling delimiter key",
			status:      http.StatusOK,
			contentType: "application/json",
			body:        fmt.Sprintf(`{"error":{"message":%q}}`, straddleAuthMsg),
			testASR:     true,
			testTTS:     true,
			wantRedacts: []string{"Basic [REDACTED] failed"},
			forbid:      []string{"Basic authentication", key, leakedSlice, "&tail_cut"},
		},
	}

	pl := newPlugin(settingsForm{}, key, "en", nil)

	checkErr := func(t *testing.T, label string, err error, wantRedacts, forbid []string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error", label)
		}
		if got := kindOf(err); got != failForbidden {
			t.Fatalf("%s: kindOf(err) = %q, want %q (err=%v)", label, got, failForbidden, err)
		}
		var f *failure
		if !errors.As(err, &f) {
			t.Fatalf("%s: expected *failure in chain: %v", label, err)
		}
		outputs := []string{f.msg, err.Error(), pl.redactErrorWith(err, key), pl.clientMessageWith(err, key)}
		for _, out := range outputs {
			for _, bad := range forbid {
				if strings.Contains(out, bad) {
					t.Fatalf("%s: output leaked %q: %q", label, bad, out)
				}
			}
		}
		rendered := err.Error()
		for _, want := range wantRedacts {
			if !strings.Contains(rendered, want) {
				t.Fatalf("%s: expected redacted text %q in %q", label, want, rendered)
			}
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			if tc.testASR {
				_, asrErr := transcribeWAV(t.Context(), srv.Client(), srv.URL+"/asr", key, make([]byte, bytesPerSec/2), 0)
				checkErr(t, "ASR", asrErr, tc.wantRedacts, tc.forbid)
				if code := transcriptionCode(asrErr); code != wire.TEUpstreamForbidden {
					t.Fatalf("ASR transcriptionCode = %q, want %q", code, wire.TEUpstreamForbidden)
				}
			}
			if tc.testTTS {
				ttsErr := synthesize(t.Context(), srv.Client(), srv.URL+"/tts", key, voiceStella, "hi", func(int, []byte) error { return nil })
				checkErr(t, "TTS", ttsErr, tc.wantRedacts, tc.forbid)
				status, reason := speakStatus(ttsErr)
				if status != http.StatusBadGateway || reason != "upstream_forbidden" {
					t.Fatalf("TTS speakStatus = (%d, %q), want (%d, %q)", status, reason, http.StatusBadGateway, "upstream_forbidden")
				}
			}
		})
	}
}
