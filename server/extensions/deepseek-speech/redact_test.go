package deepseekspeech

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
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
			{"https://api.example/v1?key=[REDACTED]&mode=00", "", "https://api.example/v1?key=[REDACTED]&mode=00"},
			{"https://api.example/v1?key=[REDACTED]leaked_suffix&mode=00", "", "https://api.example/v1?key=[REDACTED]&mode=00"},
			{"[https://api.example/v1?key=sec123]", "", "[https://api.example/v1?key=[REDACTED]]"},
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

func TestRapidRedactSecretsInvariants(t *testing.T) {
	secretQueryNames := []string{
		"key", "token", "access_token", "api_key", "api-key",
		"secret", "signature", "password", "refresh_token",
	}
	nonSecretQueryNames := []string{"mode", "id", "lang", "ok"}
	assignNames := []string{
		"api_key", "api-key", "access_token", "password", "secret", "DEEPSEEK_API_KEY",
	}

	var checked int
	rapid.Check(t, func(rt *rapid.T) {
		left := rapid.StringMatching(`[a-zA-Z0-9]{4,8}`).Draw(rt, "left")
		right := rapid.StringMatching(`[a-zA-Z0-9]{4,8}`).Draw(rt, "right")
		delim := rapid.SampledFrom([]string{"", ")", "]"}).Draw(rt, "url_delim")
		urlPass := left + delim + right
		plainSec := left + "_" + right

		// 1. URL userinfo password (including ')' and ']') is scrubbed and idempotent.
		urlIn := `Post "https://user:` + urlPass + `@proxy.example:8080/v1"`
		urlOut := redactSecrets(urlIn, "")
		if strings.Contains(urlOut, urlPass) {
			rt.Fatalf("URL userinfo leaked %q in %q", urlPass, urlOut)
		}
		if again := redactSecrets(urlOut, ""); again != urlOut {
			rt.Fatalf("redactSecrets not idempotent on URL: %q -> %q", urlOut, again)
		}

		// 2. Credential query params are scrubbed while unrelated params stay intact.
		secParam := rapid.SampledFrom(secretQueryNames).Draw(rt, "sec_param")
		keepParam := rapid.SampledFrom(nonSecretQueryNames).Draw(rt, "keep_param")
		keepVal := rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "keep_val")
		keepPair := keepParam + "=" + keepVal
		qIn := "https://api.example/v1?" + secParam + "=" + plainSec + "&" + keepPair
		qOut := redactSecrets(qIn, "")
		if strings.Contains(qOut, plainSec) {
			rt.Fatalf("query secret leaked %q in %q", plainSec, qOut)
		}
		if !strings.Contains(qOut, keepPair) {
			rt.Fatalf("non-secret query param %q lost in %q", keepPair, qOut)
		}
		if again := redactSecrets(qOut, ""); again != qOut {
			rt.Fatalf("redactSecrets not idempotent on query: %q -> %q", qOut, again)
		}

		// 3. Named assignments (JSON, quoted, env) and bare auth schemes are scrubbed.
		aName := rapid.SampledFrom(assignNames).Draw(rt, "assign_name")
		for _, sample := range []string{
			`{"` + aName + `":"` + plainSec + `"}`,
			aName + `="` + plainSec + `"`,
			aName + `=` + plainSec,
			"Basic " + plainSec,
			"Bearer " + plainSec,
		} {
			out := redactSecrets(sample, "")
			if strings.Contains(out, plainSec) {
				rt.Fatalf("sample %q leaked %q in %q", sample, plainSec, out)
			}
			if again := redactSecrets(out, ""); again != out {
				rt.Fatalf("redactSecrets not idempotent on %q: %q -> %q", sample, out, again)
			}
		}

		// 4. Request-scoped token is scrubbed verbatim and path/query-escaped.
		tok := left + "+/" + right
		esc := url.PathEscape(tok)
		tokIn := "upstream rejected " + tok + " at /v1/" + esc
		tokOut := redactSecrets(tokIn, tok)
		if strings.Contains(tokOut, tok) || strings.Contains(tokOut, esc) {
			rt.Fatalf("token leaked in %q", tokOut)
		}
		checked++
	})
	minChecks := 50
	if testing.Short() {
		minChecks = 10
	}
	if checked < minChecks {
		t.Fatalf("anti-vacuity: checked=%d", checked)
	}
}
