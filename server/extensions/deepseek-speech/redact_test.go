package deepseekspeech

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

func TestScrubErrorRedactsDelimiterRequestKeysBeforeGenericPass(t *testing.T) {
	sentinel := errors.New("upstream sentinel")

	t.Run("failure msg and wrapped err with ampersand keys", func(t *testing.T) {
		cases := []struct {
			name   string
			key    string
			suffix string
			err    error
			keep   string
		}{
			{
				name:   "sk-prefixed key in failure msg",
				key:    "sk-prefix123&tailSecret999",
				suffix: "tailSecret999",
				err: &failure{
					service: serviceTTS,
					kind:    failForbidden,
					status:  http.StatusUnauthorized,
					msg:     "rejected sk-prefix123&tailSecret999",
				},
			},
			{
				name:   "opaque key in bearer error",
				key:    "opaquePrefix&suffixSecret888",
				suffix: "suffixSecret888",
				err: &failure{
					service: serviceASR,
					kind:    failNetwork,
					err:     fmt.Errorf("Authorization: Bearer opaquePrefix&suffixSecret888: %w", sentinel),
				},
			},
			{
				name:   "opaque key in query URL error",
				key:    "qPrefix&qSuffixSecret777",
				suffix: "qSuffixSecret777",
				err: &failure{
					service: serviceASR,
					kind:    failNetwork,
					err:     fmt.Errorf(`Post "https://api.example/v1?key=qPrefix&qSuffixSecret777&mode=live": %w`, sentinel),
				},
				keep: "mode=live",
			},
			{
				name:   "wrapped failure preserves unwrap and scrubs key first",
				key:    "sk-wrapPrefix&wrapTail666",
				suffix: "wrapTail666",
				err: fmt.Errorf("outer context: %w", &failure{
					service: serviceTTS,
					kind:    failForbidden,
					status:  http.StatusForbidden,
					msg:     "invalid key sk-wrapPrefix&wrapTail666",
					err:     sentinel,
				}),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if !validSecret(tc.key) {
					t.Fatalf("test key %q should be validSecret", tc.key)
				}
				scrubbed := scrubError(tc.err, tc.key)
				got := scrubbed.Error()
				if strings.Contains(got, tc.key) || strings.Contains(got, tc.suffix) {
					t.Fatalf("scrubError leaked key/suffix %q in %q", tc.suffix, got)
				}
				if tc.keep != "" && !strings.Contains(got, tc.keep) {
					t.Fatalf("scrubError dropped %q from %q", tc.keep, got)
				}
				var f *failure
				if !errors.As(scrubbed, &f) {
					t.Fatalf("scrubError broke errors.As(*failure) on %T", scrubbed)
				}
				if errors.Is(tc.err, sentinel) && !errors.Is(scrubbed, sentinel) {
					t.Fatalf("scrubError broke errors.Is(sentinel)")
				}
			})
		}
	})

	t.Run("plugin redactErrorWith and end-to-end requests scrub ampersand keys", func(t *testing.T) {
		const activeKey = "sk-activePart&activeTail555"
		const candidateKey = "sk-candPart&candTail444"
		if !validSecret(activeKey) || !validSecret(candidateKey) {
			t.Fatal("test keys must be validSecret")
		}

		rawFailure := &failure{
			service: serviceTTS,
			kind:    failForbidden,
			status:  http.StatusUnauthorized,
			msg:     "rejected " + activeKey + " and " + candidateKey,
		}
		pl := newPlugin(settingsForm{}, activeKey, "en", log.New(io.Discard, "", 0))
		got := pl.redactErrorWith(rawFailure, candidateKey)
		for _, leaked := range []string{"activeTail555", "candTail444", activeKey, candidateKey} {
			if strings.Contains(got, leaked) {
				t.Fatalf("redactErrorWith leaked %q in %q", leaked, got)
			}
		}

		origTTS := deepSeekTTSURL
		origASR := deepSeekASRURL
		t.Cleanup(func() {
			deepSeekTTSURL = origTTS
			deepSeekASRURL = origASR
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"rejected ` + candidateKey + `"}}`))
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"
		deepSeekASRURL = srv.URL + "/v1/tools/asr"

		var logBuf bytes.Buffer
		pl2 := newPlugin(settingsForm{}, activeKey, "en", log.New(&logBuf, "", 0))
		res := pl2.checkSettings(t.Context(), settingsForm{}, candidateKey, srv.Client())
		if res.Ok {
			t.Fatal("expected checkSettings failure")
		}
		if strings.Contains(logBuf.String(), "candTail444") || strings.Contains(logBuf.String(), candidateKey) {
			t.Fatalf("checkSettings log leaked key suffix: %q", logBuf.String())
		}
		_, err := transcribeWAV(t.Context(), srv.Client(), deepSeekASRURL, candidateKey, make([]byte, bytesPerSec/2), 0)
		if err == nil || strings.Contains(err.Error(), "candTail444") || kindOf(err) != failForbidden || statusOf(err) != http.StatusUnauthorized {
			t.Fatalf("transcribeWAV error leaked or misclassified: %v (kind=%s status=%d)", err, kindOf(err), statusOf(err))
		}
		err = synthesize(t.Context(), srv.Client(), deepSeekTTSURL, candidateKey, voiceStella, "hi", func(int, []byte) error { return nil })
		if err == nil || strings.Contains(err.Error(), "candTail444") || kindOf(err) != failForbidden || statusOf(err) != http.StatusUnauthorized {
			t.Fatalf("synthesize error leaked or misclassified: %v (kind=%s status=%d)", err, kindOf(err), statusOf(err))
		}
	})
}

func TestRedactQuerySecretsHandlesEmbeddedClosingDelimiters(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://api.example/v1?signature=abc)def&id=9", "https://api.example/v1?signature=[REDACTED]&id=9"},
		{"https://api.example/v1?signature=abc]def&id=9", "https://api.example/v1?signature=[REDACTED]&id=9"},
		{"https://api.example/v1?token=a)b]c)d&mode=live", "https://api.example/v1?token=[REDACTED]&mode=live"},
		{"https://api.example/v1?signature=abc)&id=9", "https://api.example/v1?signature=[REDACTED]&id=9"},
		{"https://api.example/v1?signature=abc]&id=9", "https://api.example/v1?signature=[REDACTED]&id=9"},
		{"https://api.example/v1?key=abc)def", "https://api.example/v1?key=[REDACTED]"},
		{"https://api.example/v1?key=abc]def", "https://api.example/v1?key=[REDACTED]"},
		{"(https://api.example/v1?key=abc)def)", "(https://api.example/v1?key=[REDACTED])"},
		{"[https://api.example/v1?key=abc]def]", "[https://api.example/v1?key=[REDACTED]]"},
		{"[https://api.example/v1?token=abc)def]", "[https://api.example/v1?token=[REDACTED]]"},
		{"[https://api.example/v1?token=secret]", "[https://api.example/v1?token=[REDACTED]]"},
		{"([https://api.example/v1?token=abc)def])", "([https://api.example/v1?token=[REDACTED]])"},
		{"(https://api.example/v1?key=secret)", "(https://api.example/v1?key=[REDACTED])"},
		{"[https://api.example/v1?key=secret]", "[https://api.example/v1?key=[REDACTED]]"},
		{"([https://api.example/v1?key=secret])", "([https://api.example/v1?key=[REDACTED]])"},
		{"see (https://api.example/v1?key=secret) failed", "see (https://api.example/v1?key=[REDACTED]) failed"},
		{`"(https://api.example/v1?key=abc)def)"`, `"(https://api.example/v1?key=[REDACTED])"`},
	}
	for _, tc := range cases {
		got := redactSecrets(tc.in, "")
		if got != tc.want {
			t.Errorf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if again := redactSecrets(got, ""); again != got {
			t.Errorf("redactSecrets not idempotent on %q: %q -> %q", tc.in, got, again)
		}
	}
}

func TestRedactLowercaseCustomAuthorizationSchemes(t *testing.T) {
	cases := []struct {
		in     string
		secret string
		want   string
	}{
		{"Authorization: hmac cred_secret_123", "cred_secret_123", "Authorization: [REDACTED]"},
		{`Authorization: hawk id="u1", mac="hawk_secret_456"`, "hawk_secret_456", "Authorization: [REDACTED]"},
		{"Proxy-Authorization: custom proxy_secret_789", "proxy_secret_789", "Proxy-Authorization: [REDACTED]"},
		{"Authorization: customscheme part1 part2", "part2", "Authorization: [REDACTED]"},
		{"Authorization: hmac cred_secret_123\nX-Trace: ok", "cred_secret_123", "Authorization: [REDACTED]\nX-Trace: ok"},
		{"Authorization: [REDACTED]", "", "Authorization: [REDACTED]"},
		{"Authorization: [REDACTED] while retrying", "", "Authorization: [REDACTED] while retrying"},
		{"Authorization: Bearer [REDACTED] while retrying", "", "Authorization: Bearer [REDACTED] while retrying"},
		{"(Authorization: tok123) trailing prose", "tok123", "(Authorization: [REDACTED]) trailing prose"},
		{`Authorization: "hmac cred_secret_123" trailing prose`, "cred_secret_123", `Authorization: "[REDACTED]" trailing prose`},
		{"hmac check failed", "", "hmac check failed"},
	}
	for _, tc := range cases {
		got := redactSecrets(tc.in, "")
		if tc.secret != "" && strings.Contains(got, tc.secret) {
			t.Errorf("redactSecrets(%q) leaked %q in %q", tc.in, tc.secret, got)
		}
		if got != tc.want {
			t.Errorf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if again := redactSecrets(got, ""); again != got {
			t.Errorf("redactSecrets not idempotent on %q: %q -> %q", tc.in, got, again)
		}
	}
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

		// 5. Request key containing '&' is scrubbed from failure before generic redaction.
		secLeft := "kL" + left
		secRight := "kR" + right
		ampPrefix := rapid.SampledFrom([]string{"sk-", ""}).Draw(rt, "amp_prefix")
		ampKey := ampPrefix + secLeft + "&" + secRight
		sentinel := errors.New("rapid sentinel")
		failErr := &failure{
			service: serviceTTS,
			kind:    failForbidden,
			status:  http.StatusUnauthorized,
			msg:     "rejected " + ampKey,
			err:     fmt.Errorf("Authorization: Bearer %s: %w", ampKey, sentinel),
		}
		scrubbed := scrubError(failErr, ampKey)
		scrubbedText := scrubbed.Error()
		if strings.Contains(scrubbedText, ampKey) || strings.Contains(scrubbedText, secLeft) || strings.Contains(scrubbedText, secRight) {
			rt.Fatalf("scrubError leaked key %q (suffix %q) in %q", ampKey, secRight, scrubbedText)
		}
		var unwrapFailure *failure
		if !errors.As(scrubbed, &unwrapFailure) || !errors.Is(scrubbed, sentinel) {
			rt.Fatalf("scrubError broke unwrap chain for %T", scrubbed)
		}
		if again := redactSecrets(scrubbedText, ampKey); again != scrubbedText {
			rt.Fatalf("scrubError output not idempotent: %q -> %q", scrubbedText, again)
		}

		// 6. Query credentials containing ')' or unpaired ']' scrub without leaking suffix
		// while preserving outer wrappers and non-secret parameters.
		qDelim := rapid.SampledFrom([]string{")", "]", ")]", "])"}).Draw(rt, "q_delim")
		qSec := secLeft + qDelim + secRight
		qDelimIn := "https://api.example/v1?" + secParam + "=" + qSec + "&" + keepPair
		qDelimOut := redactSecrets(qDelimIn, "")
		if strings.Contains(qDelimOut, secLeft) || strings.Contains(qDelimOut, secRight) {
			rt.Fatalf("query credential with delimiter %q leaked in %q", qSec, qDelimOut)
		}
		if !strings.Contains(qDelimOut, keepPair) {
			rt.Fatalf("non-secret query param %q lost in %q", keepPair, qDelimOut)
		}
		if again := redactSecrets(qDelimOut, ""); again != qDelimOut {
			rt.Fatalf("query delimiter redaction not idempotent: %q -> %q", qDelimOut, again)
		}
		wrapOpen, wrapClose := "(", ")"
		if rapid.Bool().Draw(rt, "bracket_wrap") {
			wrapOpen, wrapClose = "[", "]"
		}
		wrappedIn := wrapOpen + "https://api.example/v1?" + secParam + "=" + qSec + wrapClose
		wrappedOut := redactSecrets(wrappedIn, "")
		wantWrapped := wrapOpen + "https://api.example/v1?" + secParam + "=[REDACTED]" + wrapClose
		if wrappedOut != wantWrapped {
			rt.Fatalf("wrapped query redaction = %q, want %q", wrappedOut, wantWrapped)
		}
		if again := redactSecrets(wrappedOut, ""); again != wrappedOut {
			rt.Fatalf("wrapped query redaction not idempotent: %q -> %q", wrappedOut, again)
		}

		// 7. Lowercase custom Authorization / Proxy-Authorization schemes scrub credentials
		// while keeping already-redacted trailing prose intact and idempotent.
		authHeader := rapid.SampledFrom([]string{"Authorization", "Proxy-Authorization"}).Draw(rt, "auth_header")
		customScheme := rapid.StringMatching(`[a-z]{2,10}`).Filter(func(s string) bool {
			return !isKnownAuthScheme(s)
		}).Draw(rt, "custom_scheme")
		authIn := authHeader + ": " + customScheme + " " + secLeft + " " + secRight
		authOut := redactSecrets(authIn, "")
		if strings.Contains(authOut, secLeft) || strings.Contains(authOut, secRight) {
			rt.Fatalf("lowercase custom auth scheme %q leaked credential in %q", authIn, authOut)
		}
		if again := redactSecrets(authOut, ""); again != authOut {
			rt.Fatalf("lowercase custom auth redaction not idempotent: %q -> %q", authOut, again)
		}
		proseIn := authHeader + ": [REDACTED] retry " + keepVal
		if proseOut := redactSecrets(proseIn, ""); proseOut != proseIn {
			rt.Fatalf("already-redacted auth prose mutated: %q -> %q", proseIn, proseOut)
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

	t.Run("proxy env password straddling 200-rune cut is scrubbed before truncation", func(t *testing.T) {
		const proxyPass = "pxHead&pxTailCut99"
		proxyURL := (&url.URL{
			Scheme: "http",
			User:   url.UserPassword("proxyuser", proxyPass),
			Host:   "127.0.0.1:8080",
		}).String()
		t.Setenv("HTTPS_PROXY", proxyURL)
		msg := strings.Repeat("m", 156) + "https://example.com/v1?api_key=" + proxyPass
		got := readErrorMessage(strings.NewReader(msg))
		for _, forbidden := range []string{proxyPass, "pxHead", "pxTail"} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("readErrorMessage leaked proxy env password %q across 200-rune boundary: %q", forbidden, got)
			}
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
