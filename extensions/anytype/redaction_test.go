package main

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	for _, key := range proxyEnvVars {
		_ = os.Setenv(key, "")
	}
	os.Exit(m.Run())
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range proxyEnvVars {
		t.Setenv(key, "")
	}
}

func TestRedactionNormalizesControlBiDiAndInvisibleFormatsBeforeMasking(t *testing.T) {
	clearProxyEnv(t)
	token := "secret-token-123"
	raw := "prefix sec\u202eret\u200b-token-123\x00 suffix\u2028next"
	got := redactSecrets(raw, token)
	if strings.Contains(got, token) || strings.Contains(got, "secret") || strings.Contains(got, "-123") {
		t.Fatalf("normalized secret leaked: %q", got)
	}
	for _, forbidden := range []string{"\u202e", "\u200b", "\x00", "\n", "\u2028"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("single-line redaction kept unsafe rune %q: %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "prefix") || !strings.Contains(got, "suffix") || !strings.Contains(got, "next") {
		t.Fatalf("normalization dropped surrounding text: %q", got)
	}

	multiline := "first\u202e line\nsecond\u200b line\nBearer " + token + "\nfourth line"
	redacted := redactMultiline(multiline, token)
	if strings.Count(redacted, "\n") != 3 {
		t.Fatalf("multiline redaction changed line count: %q", redacted)
	}
	if strings.Contains(redacted, "\u202e") || strings.Contains(redacted, "\u200b") || strings.Contains(redacted, token) {
		t.Fatalf("multiline redaction leaked unsafe content: %q", redacted)
	}
	if !strings.Contains(redacted, "first line") || !strings.Contains(redacted, "fourth line") {
		t.Fatalf("multiline redaction damaged plain lines: %q", redacted)
	}
}

func TestRedactionPercentEncodedCredentialsMatchHexCaseInsensitively(t *testing.T) {
	clearProxyEnv(t)
	token := "ab/cd"
	upper := url.QueryEscape(token)
	lower := strings.ToLower(upper)
	if !strings.Contains(upper, "%2F") || !strings.Contains(lower, "%2f") {
		t.Fatalf("test token did not produce mixed-case escapes: %q %q", upper, lower)
	}
	for _, text := range []string{
		"query token=" + upper,
		"query token=" + lower,
		"path/" + strings.ReplaceAll(lower, "%2f", "%2F"),
	} {
		got := redactSecrets(text, token)
		if strings.Contains(got, upper) || strings.Contains(got, lower) || strings.Contains(strings.ToLower(got), "%2f") {
			t.Fatalf("percent-encoded token leaked: %q -> %q", text, got)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("expected redaction marker in %q", got)
		}
	}

	spaced := "ab cd"
	pathEscaped := url.PathEscape(spaced)
	queryEscaped := url.QueryEscape(spaced)
	for _, escaped := range []string{pathEscaped, strings.ToLower(pathEscaped), queryEscaped, strings.ToLower(queryEscaped)} {
		got := redactSecrets("value="+escaped, spaced)
		if strings.Contains(strings.ToLower(got), strings.ToLower(escaped)) {
			t.Fatalf("escaped credential %q leaked: %q", escaped, got)
		}
	}

	t.Setenv("HTTPS_PROXY", "http://proxyuser:pr%2foxy%40pass@proxy.local:8080")
	for _, text := range []string{
		"proxy=http://proxyuser:pr%2foxy%40pass@proxy.local:8080",
		"proxy=http://proxyuser:pr%2Foxy%40pass@proxy.local:8080",
		"raw pr/oxy@pass",
	} {
		got := redactSecrets(text, "")
		for _, leak := range []string{"pr/oxy", "pr%2f", "pr%2F", "pr%40", "pr@", "proxyuser"} {
			if strings.Contains(strings.ToLower(got), strings.ToLower(leak)) {
				t.Fatalf("proxy credential leaked %q: %q -> %q", leak, text, got)
			}
		}
	}
}

func TestRedactionReplacesKnownSecretsBeforeGenericRules(t *testing.T) {
	clearProxyEnv(t)
	// A known credential containing a space would be cut in half if the bare
	// Bearer rule ran first; replacing explicit secrets first masks the whole
	// value.
	token := "known secret-456"
	got := redactSecrets("Bearer "+token+" tail", token)
	if strings.Contains(got, "secret-456") || strings.Contains(got, "known") {
		t.Fatalf("explicit secret with space leaked: %q", got)
	}
	if !strings.Contains(got, "tail") {
		t.Fatalf("explicit replacement swallowed unrelated trailing text: %q", got)
	}
	if !strings.Contains(got, "Bearer [REDACTED]") {
		t.Fatalf("expected Bearer keyword preserved: %q", got)
	}

	// The API key inside a header or URL is replaced by the explicit secret
	// pass before generic rules run, and the generic pass still redacts the
	// remaining header/URL wrapper.
	token2 := "abc123key"
	got = redactSecrets("Authorization: Bearer "+token2+"\nhttps://user:"+token2+"@host/x", token2)
	for _, leak := range []string{token2, "user"} {
		if strings.Contains(got, leak) {
			t.Fatalf("header or URL leaked %q: %q", leak, got)
		}
	}
}

func TestRedactionBareBearerAndBasicOnlyMatchCredentialShapedToken(t *testing.T) {
	clearProxyEnv(t)
	prose := []string{
		"Basic setup instructions",
		"Bearer token expired",
		"Use Basic auth here",
		"Basic authentication is required",
		"Bearer short",
		"bearer lowercase words only",
		"Basic Auth",
		"Basic Authentication is required",
		"Bearer Credentials expired",
		"Basic Authorization header",
		"X-Bearer abc123 stays",
	}
	for _, text := range prose {
		if got := redactSecrets(text, ""); got != text {
			t.Fatalf("prose was altered: %q -> %q", text, got)
		}
	}

	credentials := map[string]string{
		"Bearer abc123 def":                        "Bearer [REDACTED] def",
		"Basic dXNlcjpwYXNz":                       "Basic [REDACTED]",
		"bearer eyJhbGciOiJIUzI1NiJ9.payload.sig":  "bearer [REDACTED]",
		"Basic QUJDREVGR0hJSktMTU5PUA==":           "Basic [REDACTED]",
		"Bearer abcdefghijklmnopqrst":              "Bearer [REDACTED]",
		"Bearer abc-123":                           "Bearer [REDACTED]",
		"prefix Bearer \"abc123\" suffix":          "prefix Bearer [REDACTED] suffix",
		"Bearer super-secret-anytype-token-999 ok": "Bearer [REDACTED] ok",
	}
	for in, want := range credentials {
		if got := redactSecrets(in, ""); got != want {
			t.Fatalf("bare credential %q -> %q, want %q", in, got, want)
		}
	}

	if got := redactSecrets("Authorization: Bearer abc123 next words", ""); strings.Contains(got, "abc123") || !strings.Contains(got, "Authorization: [REDACTED]") {
		t.Fatalf("header redaction failed: %q", got)
	}
	multiline := "Authorization:\n  Bearer abc123\nBasic setup instructions\nnext"
	got := redactMultiline(multiline, "")
	if strings.Contains(got, "abc123") {
		t.Fatalf("next-line header value leaked: %q", got)
	}
	if !strings.Contains(got, "Basic setup instructions") || !strings.Contains(got, "\nnext") {
		t.Fatalf("multiline redaction damaged prose or line breaks: %q", got)
	}
}

func TestRedactionURLUserinfoOnlyChecksAuthority(t *testing.T) {
	clearProxyEnv(t)
	kept := []string{
		"https://medium.com/@alice/post",
		"https://example.com/path/@alice?next=/@bob#@carol",
		"contact alice@example.com for help",
	}
	for _, text := range kept {
		if got := redactSecrets(text, ""); got != text {
			t.Fatalf("ordinary @ text was altered: %q -> %q", text, got)
		}
	}

	cases := map[string]string{
		"https://user:pass@host/path":                "https://[REDACTED]@host/path",
		"http://alice:proxypass123@proxy.local:8080": "http://[REDACTED]@proxy.local:8080",
		"https://user:pass@host\\@evil/path":         "https://[REDACTED]@evil/path",
		"https://user:pass@host?email=@x":            "https://[REDACTED]@host?email=@x",
		"https://user:pass@host#frag@x":              "https://[REDACTED]@host#frag@x",
		"see https://user:pass@host\\path end":       "see https://[REDACTED]@host\\path end",
		"https://a.com,https://user:pass@b.com":      "https://a.com,https://[REDACTED]@b.com",
		"https://a.com;https://user:pass@b.com":      "https://a.com;https://[REDACTED]@b.com",
		"https://a.com)https://user:pass@b.com":      "https://a.com)https://[REDACTED]@b.com",
		"https://a.com]https://user:pass@b.com":      "https://a.com]https://[REDACTED]@b.com",
		"(https://user:pass@host)":                   "(https://[REDACTED]@host)",
		"https://user:pass@a.com,https://b.com":      "https://[REDACTED]@a.com,https://b.com",
	}
	for in, want := range cases {
		if got := redactSecrets(in, ""); got != want {
			t.Fatalf("URL redaction %q -> %q, want %q", in, got, want)
		}
	}
}

func TestRedactionMarkerCollisionAndIdempotence(t *testing.T) {
	clearProxyEnv(t)
	got := redactSecrets("RED value RED", "RED")
	if strings.Contains(got, "RED") {
		t.Fatalf("marker collided with token: %q", got)
	}
	if got != "*** value ***" {
		t.Fatalf("unexpected collision marker: %q", got)
	}
	text := "Authorization: Bearer abc123 https://user:pass@host/x token-999"
	token := "token-999"
	once := redactSecrets(text, token)
	twice := redactSecrets(once, token)
	if once != twice {
		t.Fatalf("redaction is not idempotent: %q vs %q", once, twice)
	}
	if containsCredential("Basic setup instructions", "") {
		t.Fatal("ordinary prose was treated as a credential")
	}
	if !containsCredential("prefix token-999 suffix", token) {
		t.Fatal("known token was not detected as a credential")
	}
	if !typeContainsSecretOrMarker("[REDACTED]", "") || !typeContainsSecretOrMarker("[redacted]", "") {
		t.Fatal("redaction marker was not detected")
	}
}

func TestRedactionHandlesUnicodeWhitespaceAndVariationSelectors(t *testing.T) {
	clearProxyEnv(t)
	for _, raw := range []string{
		"Authorization:\u00a0Bearer abc123",
		"Authorization:\u3000Basic dXNlcjpwYXNz",
		"Bearer\u00a0abc123 tail",
		"Basic\u3000dXNlcjpwYXNz",
	} {
		got := redactSecrets(raw, "")
		if strings.Contains(got, "abc123") || strings.Contains(got, "dXNlcjpwYXNz") {
			t.Fatalf("unicode whitespace bypassed redaction: %q -> %q", raw, got)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("unicode whitespace case missing marker: %q -> %q", raw, got)
		}
	}
	if got := redactSecrets("Basic\u00a0setup\u00a0instructions", ""); got != "Basic setup instructions" {
		t.Fatalf("prose normalization = %q", got)
	}

	token := "abcdefgh"
	for _, raw := range []string{
		"key abcd\ufe0fefgh",
		"key abcd\u2060efgh",
		"key abcd\u00adefgh",
		"key abcd\u180befgh",
	} {
		got := redactSecrets(raw, token)
		if strings.Contains(got, "abcd") || strings.Contains(got, "efgh") || strings.Contains(got, "\ufe0f") || strings.Contains(got, "\u2060") || strings.Contains(got, "\u00ad") {
			t.Fatalf("invisible format bypassed redaction: %q -> %q", raw, got)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("invisible format case missing marker: %q -> %q", raw, got)
		}
	}

	hiddenToken := "abc\u200bdef"
	got := redactSecrets("Bearer abc\u200bdef and abcdef", hiddenToken)
	if strings.Contains(got, "abcdef") || strings.Contains(got, "abc") || strings.Contains(got, "def") {
		t.Fatalf("secret containing an invisible format leaked after normalization: %q", got)
	}
	if !strings.Contains(got, "Bearer [REDACTED] and [REDACTED]") {
		t.Fatalf("normalized secret variants were not redacted: %q", got)
	}
}

func TestRedactionMergesIntervalsForSubstringSecretsAndMultiParameterHeaders(t *testing.T) {
	clearProxyEnv(t)

	digest := "Authorization: Digest username=\"Mufasa\", realm=\"testrealm@host.com\", nonce=\"dcd98b7102dd2f0e8b11d0f600bfb0c093\", uri=\"/dir/index.html\", response=\"6629fae49393a05397450978507c4ef1\"\n" +
		"Authorization: Negotiate YIIFzgYJKoZIhvcNAQcCoIIFvjCCBboCAQExDzANBglghkgBZQMEAgEFADALBgkqhkiG9w0BBwGgggWEMIIFgDCCBGi"
	markerA := chooseRedactionMarker([]string{"A"})
	got := redactMultiline(digest, "A")
	if strings.Count(got, "\n") != 1 {
		t.Fatalf("Digest/Negotiate lines changed line count: %q", got)
	}
	for _, leak := range []string{"Mufasa", "dcd98b", "6629fa", "YIIFzg", "Authorization:"} {
		if strings.Contains(got, leak) {
			t.Fatalf("secret A leaked %q from Digest/Negotiate: %q", leak, got)
		}
	}
	if strings.Count(got, markerA) < 2 {
		t.Fatalf("Digest/Negotiate values not both redacted with %q: %q", markerA, got)
	}
	single := redactSecrets(digest, "A")
	for _, leak := range []string{"Mufasa", "dcd98b", "6629fa", "YIIFzg"} {
		if strings.Contains(single, leak) {
			t.Fatalf("single-line Digest/Negotiate leaked %q: %q", leak, single)
		}
	}

	for _, tc := range []struct {
		token string
		in    string
		want  string
	}{
		{"Bearer", "Bearer abc123def", "[REDACTED] [REDACTED]"},
		{"Basic", "Basic dXNlcjpwYXNz", "[REDACTED] [REDACTED]"},
		{"Bearer", "Authorization: Bearer abc123", "Authorization: [REDACTED]"},
		{"Basic", "Authorization: Basic dXNlcjpwYXNz", "Authorization: [REDACTED]"},
	} {
		got := redactSecrets(tc.in, tc.token)
		if got != tc.want {
			t.Fatalf("token %q on %q = %q, want %q", tc.token, tc.in, got, tc.want)
		}
		for _, leak := range []string{"abc123def", "dXNlcjpwYXNz", "Bearer", "Basic"} {
			if tc.token != "Bearer" && leak == "Bearer" && strings.Contains(got, "Bearer") {
				t.Fatalf("Bearer keyword leaked: %q", got)
			}
			if tc.token != "Basic" && leak == "Basic" && strings.Contains(got, "Basic") {
				t.Fatalf("Basic keyword leaked: %q", got)
			}
			if (leak == "abc123def" || leak == "dXNlcjpwYXNz") && strings.Contains(got, leak) {
				t.Fatalf("credential %q leaked: %q", leak, got)
			}
		}
	}
	if got := redactSecrets("Basic dXNlcjpwYXNz", "Basic"); strings.Contains(got, "Basic") || strings.Contains(got, "dXNlcjpwYXNz") {
		t.Fatalf("Basic keyword and credential must both be redacted: %q", got)
	}
	if got := redactSecrets("Bearer abc123def", "Bearer"); strings.Contains(got, "Bearer") || strings.Contains(got, "abc123def") {
		t.Fatalf("Bearer keyword and credential must both be redacted: %q", got)
	}

	if got := redactSecrets("https://user:pass@host/path", "http"); got != "[REDACTED]s://[REDACTED]@host/path" {
		t.Fatalf("secret http with URL userinfo = %q", got)
	}
	if got := redactSecrets("https://user:pass@host/path", "https"); got != "[REDACTED]://[REDACTED]@host/path" {
		t.Fatalf("secret https with URL userinfo = %q", got)
	}

	for _, tc := range []struct {
		secret string
		text   string
		want   string
	}{
		{"ab,cd", "Bearer ab,cd tail", "Bearer [REDACTED] tail"},
		{"abc123,cd", "Bearer abc123,cd tail", "Bearer [REDACTED] tail"},
		{"ab;cd", "Bearer ab;cd tail", "Bearer [REDACTED] tail"},
		{"abc123;cd", "Bearer abc123;cd tail", "Bearer [REDACTED] tail"},
		{`ab"cd`, `Bearer ab"cd tail`, "Bearer [REDACTED] tail"},
		{"ab(cd)", "Bearer ab(cd) tail", "Bearer [REDACTED] tail"},
		{"ab)cd", "Bearer ab)cd tail", "Bearer [REDACTED] tail"},
		{"ab]cd", "Bearer ab]cd tail", "Bearer [REDACTED] tail"},
		{"ab'cd", "Bearer ab'cd tail", "Bearer [REDACTED] tail"},
		{"ab,cd", "Basic ab,cd tail", "Basic [REDACTED] tail"},
		{"abc123,cd", "Basic abc123,cd tail", "Basic [REDACTED] tail"},
	} {
		if got := redactSecrets(tc.text, tc.secret); got != tc.want {
			t.Fatalf("secret %q on %q = %q, want %q", tc.secret, tc.text, got, tc.want)
		}
	}

	aws := "Authorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20260101/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-date, Signature=fe5f80f77d5fa3beca038a248ff027d0445342fe2855ddc963176630326f1024\nnext line"
	got = redactMultiline(aws, "")
	if got != "Authorization: [REDACTED]\nnext line" {
		t.Fatalf("AWS4 header multiline = %q", got)
	}
	for _, leak := range []string{"AKIAIOSFODNN7EXAMPLE", "fe5f80f77d5fa3beca038a248ff027d0445342fe2855ddc963176630326f1024", "SignedHeaders"} {
		if strings.Contains(got, leak) {
			t.Fatalf("AWS4 header leaked %q: %q", leak, got)
		}
	}
	sep := "Authorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE, SignedHeaders=host;x-amz-date, Signature=fe5f80f77d5fa3beca038a248ff027d0445342fe2855ddc963176630326f1024 | kept tail"
	if got := redactSecrets(sep, ""); got != "Authorization: [REDACTED] | kept tail" {
		t.Fatalf("AWS4 header with separator = %q", got)
	}

	if got := redactSecrets("https://@host/path", ""); got != "https://@host/path" {
		t.Fatalf("empty URL userinfo was altered: %q", got)
	}
}
