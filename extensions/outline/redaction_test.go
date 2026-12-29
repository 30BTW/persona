package main

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func lowerHexEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			b.WriteByte('%')
			b.WriteString(strings.ToLower(s[i+1 : i+3]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func TestRedactionNormalizesBeforeRedactingKnownCredentials(t *testing.T) {
	token := "ol_api/secret+key=value&x?y"
	raw := "Prefix " + token + " suffix"
	if got := redactSecrets(raw, token); strings.Contains(got, token) || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("raw token not redacted: %q", got)
	}
	// Invisible characters inserted inside the credential must be removed before matching.
	broken := "ol_api\u200b/secret\u202e+key=\ufeffvalue&x\u2060?y"
	got := redactSecrets("Prefix "+broken+" suffix", token)
	if strings.Contains(got, "secret") || !strings.Contains(got, "[REDACTED]") || !strings.Contains(got, "Prefix ") || !strings.Contains(got, " suffix") {
		t.Fatalf("split credential survived normalization+redaction: %q", got)
	}
	for _, split := range []string{
		"ol_api\u206a/secret\ufff9+key=\U000E0020value&x\u034f?y",
		"ol_api\ufe0f/secret\u200c+key=\u200dvalue&x\u206f?y",
	} {
		got := redactSecrets("Prefix "+split+" suffix", token)
		if strings.Contains(got, "secret") || !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("invisible-format split credential survived: %q", got)
		}
	}
	// QueryEscape and PathEscape spellings match with either hex case.
	q := url.QueryEscape(token)
	p := url.PathEscape(token)
	for _, encoded := range []string{q, p, lowerHexEscapes(q), lowerHexEscapes(p)} {
		if encoded == token {
			continue
		}
		got := redactSecrets("URL ?token="+encoded+" end", token)
		if strings.Contains(got, encoded) || strings.Contains(got, strings.ToLower(encoded)) || !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("encoded credential %q not redacted: %q", encoded, got)
		}
	}
}

func TestRedactionIntervalsPreserveKeywordAndShortSecrets(t *testing.T) {
	// A keyword-like secret and the credential after it are collected on the
	// original text, so neither replacement hides the other.
	got := redactSecrets("Bearer abc12345", "Bearer")
	if strings.Contains(got, "Bearer") || strings.Contains(got, "abc12345") || strings.Count(got, "[REDACTED]") != 2 {
		t.Fatalf("keyword secret hid the following credential: %q", got)
	}
	got = redactSecrets("Authorization: Bearer secret-value-123", "secret-value-123")
	if got != "Authorization: [REDACTED]" {
		t.Fatalf("header with explicit credential = %q", got)
	}

	// A one-letter secret must not break auth header recognition.
	for _, header := range []string{
		`Authorization: Digest username="alice", realm="example", response="0123456789abcdef"`,
		"Authorization: Negotiate YIIFserviceToken==",
		`Proxy-Authorization: Digest username="bob", response="fedcba"`,
	} {
		got := redactSecrets(header, "A")
		for _, leak := range []string{"Digest", "Negotiate", "alice", "bob", "response", "0123456789abcdef", "YIIF", "fedcba"} {
			if strings.Contains(got, leak) {
				t.Fatalf("secret A leaked header value %q: %q", leak, got)
			}
		}
		if !strings.Contains(got, "***") {
			t.Fatalf("secret A marker missing: %q", got)
		}
	}

	// Scheme-word secrets must not hide the following credential tokens.
	for _, tc := range []struct{ text, secret, leak string }{
		{"Bearer abc12345", "Bearer", "abc12345"},
		{`Bearer "user:pass123"`, "Bearer", "user:pass123"},
		{"Basic dXNlcjpwYXNz", "Basic", "dXNlcjpwYXNz"},
		{"Basic alice:supersecret123", "Basic", "supersecret123"},
	} {
		got := redactSecrets(tc.text, tc.secret)
		if strings.Contains(got, tc.secret) || strings.Contains(got, tc.leak) {
			t.Fatalf("scheme secret %q leaked %q: %q", tc.secret, tc.leak, got)
		}
	}

	// An http secret must not hide URL userinfo.
	got = redactSecrets("https://user:pass@host/path", "http")
	if strings.Contains(got, "user:pass") || strings.Contains(got, "http") || !strings.Contains(got, "host/path") {
		t.Fatalf("http secret broke URL userinfo redaction: %q", got)
	}

	// Punctuation-bearing secrets after Bearer/Basic merge with the whole token
	// so no suffix leaks.
	for _, secret := range []string{
		`abc,def;ghi"jkl(mno)`,
		`abc,def;ghi'jkl(mno)`,
		`abc,def;ghi(jkl)[mno]`,
	} {
		for _, scheme := range []string{"Bearer", "Basic"} {
			text := scheme + " " + secret + "suffix123"
			got := redactSecrets(text, secret)
			if got != scheme+" [REDACTED]" {
				t.Fatalf("punctuation secret after %s = %q", scheme, got)
			}
		}
	}

	// Cross-line auth header values are redacted too.
	for _, text := range []string{
		"Authorization:\n  Digest username=\"alice\", response=\"deadbeef\"",
		"Authorization: Bearer\n  abc12345",
		"X-API-Key:\nsecret-value-123",
		"Proxy-Authorization: Basic\n  dXNlcjpwYXNz",
	} {
		got := redactSecrets(text, "")
		for _, leak := range []string{"alice", "deadbeef", "abc12345", "secret-value-123", "dXNlcjpwYXNz"} {
			if strings.Contains(got, leak) {
				t.Fatalf("cross-line header leaked %q: %q", leak, got)
			}
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("cross-line header was not redacted: %q", got)
		}
	}

	// Empty URL userinfo at offset zero is skipped.
	if got := redactSecrets("https://@example.com", ""); got != "https://@example.com" {
		t.Fatalf("empty userinfo was changed: %q", got)
	}
}

func TestProxyCredentialsAndPercentEncodedVariantsAreRedacted(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:p%40ss%2Fword@proxy.example:8080")
	text := "proxy user proxyuser password p@ss/word and encoded p%40ss%2fword and p%40ss%2Fword"
	got := redactSecrets(text, "")
	for _, leaked := range []string{"proxyuser", "p@ss/word", "p%40ss%2fword", "p%40ss%2Fword"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("proxy credential %q leaked: %q", leaked, got)
		}
	}
	if strings.Count(got, "[REDACTED]") < 4 {
		t.Fatalf("proxy credentials were not all redacted: %q", got)
	}
}

func TestBareBearerAndBasicRulesRedactSingleTokensWithoutKillingProse(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"Use Bearer abc12345 for requests", "Use Bearer [REDACTED] for requests"},
		{"Bearer abc12345 and then more text", "Bearer [REDACTED] and then more text"},
		{"bearer abc12345", "bearer [REDACTED]"},
		{"Basic dXNlcjpwYXNz", "Basic [REDACTED]"},
		{"Bearer \"abc12345\"", "Bearer \"[REDACTED]\""},
		{"Bearer 12345678", "Bearer [REDACTED]"},
		{"Bearer my-secret-token", "Bearer [REDACTED]"},
		{"Bearer abcdefghijklmnop", "Bearer [REDACTED]"},
		{"Basic setup instructions", "Basic setup instructions"},
		{"Basic setup.", "Basic setup."},
		{"Basic Setup instructions", "Basic Setup instructions"},
		{"Basic JavaScript setup", "Basic JavaScript setup"},
		{"Basic WebSocket instructions", "Basic WebSocket instructions"},
		{"Basic PostgreSQL notes", "Basic PostgreSQL notes"},
		{"Basic README.md", "Basic README.md"},
		{"Basic AUTHENTICATION", "Basic AUTHENTICATION"},
		{"Bearer token expired", "Bearer token expired"},
		{"Bearer instructions for setup", "Bearer instructions for setup"},
		{"Bearer\nabc12345", "Bearer\nabc12345"},
		{"X-Bearer abc12345", "X-Bearer abc12345"},
		{"Authorization: Bearer abc12345", "Authorization: [REDACTED]"},
		{"Proxy-Authorization: Basic dXNlcjpwYXNz", "Proxy-Authorization: [REDACTED]"},
		{"Basic alice:supersecret123", "Basic [REDACTED]"},
		{"Basic alice:password", "Basic [REDACTED]"},
		{"Bearer abc12345!tail", "Bearer [REDACTED]"},
		{"Bearer \"user:pass123\"", "Bearer \"[REDACTED]\""},
		{"Bearer\x07abc12345", "Bearer [REDACTED]"},
		{"Bearer abc12345, then", "Bearer [REDACTED], then"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.in, ""); got != tc.want {
			t.Errorf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestURLUserinfoRedactionChecksOnlyAuthority(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"https://user:pass@example.com/path", "https://[REDACTED]@example.com/path"},
		{"https://user@example.com", "https://[REDACTED]@example.com"},
		{"https://example.com/@user", "https://example.com/@user"},
		{"https://example.com?email=a@b.com", "https://example.com?email=a@b.com"},
		{"https://example.com/path/foo@bar", "https://example.com/path/foo@bar"},
		{"https://example.com#@x", "https://example.com#@x"},
		{"mailto:user@example.com", "mailto:user@example.com"},
		{"https://host\\path@evil.example/x", "https://[REDACTED]@evil.example/x"},
		{"see //user:pass@host/x", "see //[REDACTED]@host/x"},
		{"foo//bar@baz", "foo//bar@baz"},
		{"https://alice:p(ass)w0rd@example.com/x", "https://[REDACTED]@example.com/x"},
		{"https://alice:pa'ss@example.com", "https://[REDACTED]@example.com"},
		{"https://example.com,user@example.com", "https://example.com,user@example.com"},
		{"https://example.com;user@example.com", "https://example.com;user@example.com"},
		{"https://u1:p1@a.example,https://u2:p2@b.example", "https://[REDACTED]@a.example,https://[REDACTED]@b.example"},
		{"https://example.com,https://u:p@b.example", "https://example.com,https://[REDACTED]@b.example"},
		{"see https://a:b@one.example and https://example.com/@two", "see https://[REDACTED]@one.example and https://example.com/@two"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.in, ""); got != tc.want {
			t.Errorf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizationRemovesControlsBidiZeroWidthAndInvisibleFormats(t *testing.T) {
	inline := cleanInlineText("a\u200bb\u202ec\u0007d\ufeffe\u2060f\u00adg\nh\ti")
	if inline != "abc defg h i" {
		t.Fatalf("cleanInlineText = %q", inline)
	}
	multiline := cleanMultilineText("line1\u200b\r\nline2\u2028line3\u0085line4\u202e\u0007line5\tend")
	want := "line1\nline2\nline3\nline4 line5 end"
	if multiline != want {
		t.Fatalf("cleanMultilineText = %q, want %q", multiline, want)
	}
	hidden := cleanInlineText("a\u206ab\ufff9c\U000E0020d\u034fe\ufe0ff\u200cg\u200dh\u206fi")
	if hidden != "abcdefghi" {
		t.Fatalf("invisible format characters were not stripped: %q", hidden)
	}
}

func TestClipOutputBoundsRunesAndBytes(t *testing.T) {
	ascii := strings.Repeat("a", maxDigestOutputRunes+50)
	got := clipOutput(ascii, maxDigestOutputRunes, maxDigestOutputBytes)
	if len([]rune(got)) > maxDigestOutputRunes || len(got) > maxDigestOutputBytes {
		t.Fatalf("ascii clip exceeded: runes=%d bytes=%d", len([]rune(got)), len(got))
	}
	wide := strings.Repeat("字", maxDigestOutputRunes)
	got = clipOutput(wide, maxDigestOutputRunes, maxDigestOutputBytes)
	if len([]rune(got)) > maxDigestOutputRunes || len(got) > maxDigestOutputBytes {
		t.Fatalf("wide clip exceeded: runes=%d bytes=%d", len([]rune(got)), len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatal("clipped output is not valid UTF-8")
	}
	exact := strings.Repeat("b", maxDigestOutputBytes)
	if got := clipOutput(exact, maxDigestOutputRunes, maxDigestOutputBytes); got != exact {
		t.Fatalf("exact-boundary output was clipped: len=%d", len(got))
	}
}
