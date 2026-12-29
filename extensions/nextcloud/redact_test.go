package main

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(key, "")
	}
}

func TestRedactNormalizesBeforeMatchingAndPreservesProse(t *testing.T) {
	clearProxyEnv(t)
	password := "synthetic-nextcloud-app-password"
	basic := base64.StdEncoding.EncodeToString([]byte("reader:" + password))
	in := "Author\u200bization: Bearer abc123456\nBasic " + basic + "\nline " + password[:8] + "\u202e\u200b" + password[8:] + " end\nBasic setup instructions for notes"
	out := redactMultiline(in, "reader", password)
	for _, leak := range []string{password, password[:8] + password[8:], basic, "abc123456"} {
		if strings.Contains(out, leak) {
			t.Fatalf("redactMultiline leaked %q: %q", leak, out)
		}
	}
	for _, bad := range []string{"\u202e", "\u200b"} {
		if strings.Contains(out, bad) {
			t.Fatalf("redactMultiline kept invisible %q: %q", bad, out)
		}
	}
	for _, want := range []string{
		"Authorization: Bearer [REDACTED]",
		"Basic [REDACTED]",
		"line [REDACTED] end",
		"Basic setup instructions for notes",
		"\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("redactMultiline missing %q: %q", want, out)
		}
	}
}

func TestRedactPercentEncodedCredentialsCaseInsensitiveHex(t *testing.T) {
	clearProxyEnv(t)
	password := "p@ss/w d"
	query := url.QueryEscape(password)
	path := url.PathEscape(password)
	if !strings.Contains(query, "%2F") || !strings.Contains(path, "%2F") {
		t.Fatalf("unexpected escapes: query %q path %q", query, path)
	}
	lowerQuery := strings.ReplaceAll(query, "%2F", "%2f")
	lowerPath := strings.ReplaceAll(path, "%2F", "%2f")
	in := "raw " + password + "\nquery " + lowerQuery + "\npath " + lowerPath + "\nupper " + query
	out := redactMultiline(in, "reader", password)
	for _, leak := range []string{password, lowerQuery, lowerPath, query, path} {
		if leak != "" && strings.Contains(strings.ToLower(out), strings.ToLower(leak)) {
			t.Fatalf("percent-encoded redaction leaked %q: %q", leak, out)
		}
	}
	if strings.Count(out, "[REDACTED]") < 4 {
		t.Fatalf("expected four redactions: %q", out)
	}
}

func TestRedactExplicitCredentialsBeforeGenericRules(t *testing.T) {
	clearProxyEnv(t)
	password := "secret-pass-123"
	basic := base64.StdEncoding.EncodeToString([]byte("reader:" + password))
	// The explicit base64 credential is replaced before header rules run, so
	// the keyword and redaction marker survive while no token remains.
	in := "Authorization: Basic " + basic + "\nBearer " + password + "\nBasic " + password
	out := redactSecrets(in, "reader", password)
	for _, leak := range []string{password, basic} {
		if strings.Contains(out, leak) {
			t.Fatalf("explicit redaction leaked %q: %q", leak, out)
		}
	}
	for _, want := range []string{"Authorization: Basic [REDACTED]", "Bearer [REDACTED]", "Basic [REDACTED]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("explicit redaction missing %q: %q", want, out)
		}
	}
}

func TestRedactBareAuthRulesSingleTokenAndProse(t *testing.T) {
	clearProxyEnv(t)
	for _, prose := range []string{
		"Basic setup instructions",
		"Basic setup instructions for the server",
		"Bearer of good news",
		"Basic Authentication guide",
		"Bearer GoodNews today",
		"the bearer of good news and a basic plan for tokens",
		"Basic “setup instructions”",
	} {
		if got := redactSecrets(prose, "reader", "unrelated-password"); got != prose {
			t.Fatalf("bare auth rule changed prose %q -> %q", prose, got)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"Basic dXNlcjpwYXNz", "Basic [REDACTED]"},
		{"Bearer tok123 and keep", "Bearer [REDACTED] and keep"},
		{"Bearer abcdef123456 def456", "Bearer [REDACTED] def456"},
		{"basic AbCdEfGhIj", "basic [REDACTED]"},
		{`Bearer "abc123456" trailing`, `Bearer [REDACTED] trailing`},
		{`Basic "setup instructions"`, `Basic "setup instructions"`},
		{"Authorization: Bearer line-secret and more", "Authorization: Bearer [REDACTED]"},
		{"Proxy-Authorization: Basic dXNlcjpwYXNz", "Proxy-Authorization: Basic [REDACTED]"},
		{"X-Api-Key: keyvalue123", "X-Api-Key: [REDACTED]"},
	} {
		if got := redactSecrets(tc.in, "reader", "unrelated-password"); got != tc.want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// A single line must not swallow the following line.
	multi := "Authorization: Bearer firstsecret\nnext line stays"
	if got := redactSecrets(multi, "reader", "unrelated-password"); got != "Authorization: Bearer [REDACTED] next line stays" {
		t.Fatalf("header redaction swallowed next line: %q", got)
	}
}

func TestRedactURLCredentialsAuthorityOnly(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct{ in, want string }{
		{"https://example.com/path?q=1", "https://example.com/path?q=1"},
		{"https://user:pass@example.com/a", "https://[REDACTED]@example.com/a"},
		{"https://user:pass@example.com:8080/a?x=1#f", "https://[REDACTED]@example.com:8080/a?x=1#f"},
		{"https://user:p@ss@example.com/a", "https://[REDACTED]@example.com/a"},
		{"https://example.com/@alice/post", "https://example.com/@alice/post"},
		{"https://example.com/users/@alice", "https://example.com/users/@alice"},
		{"https://example.com/path?email=a@b.com", "https://example.com/path?email=a@b.com"},
		{"https://example.com/#a@b", "https://example.com/#a@b"},
		{"https://user:pass\\@host.example/x", "https://[REDACTED]@host.example/x"},
		{"https://example.com\\@evil.com", "https://[REDACTED]@evil.com"},
		{"https://example.com/path\\@x", "https://example.com/path\\@x"},
		{"visit http://example.com/a now", "visit http://example.com/a now"},
		{"mailto:user@example.com", "mailto:user@example.com"},
	} {
		if got := redactSecrets(tc.in, "", ""); got != tc.want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactMultilinePreservesLineBreaksAndJoiners(t *testing.T) {
	clearProxyEnv(t)
	password := "synthetic-nextcloud-app-password"
	joined := "\U0001F468\u200d\U0001F469\u200d\U0001F467 family and می\u200cخواهم"
	if got := redactMultiline(joined, "reader", password); got != joined {
		t.Fatalf("redaction changed ordinary joiner text: %q", got)
	}
	in := "line one " + password + "\nline two https://user:secretpass@example.com/a\nline three"
	out := redactMultiline(in, "reader", password)
	for _, leak := range []string{password, "secretpass", "user:secretpass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("multiline redaction leaked %q: %q", leak, out)
		}
	}
	if !strings.Contains(out, "line one [REDACTED]\nline two https://[REDACTED]@example.com/a\nline three") {
		t.Fatalf("multiline redaction changed line breaks: %q", out)
	}
	// Ordinary joiner text stays intact even when an unrelated secret on
	// another line is redacted.
	mixed := joined + "\nline " + password
	if got := redactMultiline(mixed, "reader", password); !strings.Contains(got, joined) || strings.Contains(got, password) {
		t.Fatalf("unrelated secret changed joiners: %q", got)
	}
	// A secret split by ZWJ is still detected and removed.
	split := password[:8] + "\u200d" + password[8:]
	if got := redactMultiline("keep "+split, "reader", password); strings.Contains(got, password[:8]) || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("joiner-split secret leaked: %q", got)
	}
}

func TestRedactSecretsIdempotentAndMarkerSafe(t *testing.T) {
	clearProxyEnv(t)
	for _, password := range []string{"REDACTED", "RED", "ACT", "secret-pass"} {
		once := redactSecrets("token "+password+" and Basic "+password, "reader", password)
		twice := redactSecrets(once, "reader", password)
		if once != twice {
			t.Fatalf("password %q not idempotent: %q vs %q", password, once, twice)
		}
		if strings.Contains(once, "[[") {
			t.Fatalf("password %q expanded markers: %q", password, once)
		}
	}
}

func TestRedactProxyCredentialsFromEnvironment(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	in := "via proxyuser:proxypass and " + url.QueryEscape("proxyuser:proxypass") + " plus proxyuser and proxypass"
	out := redactSecrets(in, "reader", "unrelated-password")
	for _, leak := range []string{"proxyuser", "proxypass", url.QueryEscape("proxyuser:proxypass")} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(leak)) {
			t.Fatalf("proxy redaction leaked %q: %q", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("proxy redaction missing marker: %q", out)
	}
}

func TestSanitizeFunctionsRemoveInvisibleFormats(t *testing.T) {
	in := "Li\u202ene\u200b1\x00\x07\u2028Line2\ufeff\u00ad\u2060\u180e"
	got := sanitizeMultilineText(in)
	for _, bad := range []string{"\u202e", "\u200b", "\x00", "\x07", "\ufeff", "\u00ad", "\u2060", "\u180e"} {
		if strings.Contains(got, bad) {
			t.Fatalf("sanitizeMultilineText kept %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, "Line1") || !strings.Contains(got, "Line2") || !strings.Contains(got, "\n") {
		t.Fatalf("sanitizeMultilineText lost text or newlines: %q", got)
	}
	inline := sanitizeSingleLine("a\nb\tc\u202ed\u200be\u2060f")
	if strings.ContainsAny(inline, "\n\t\u202e\u200b\u2060") || inline != "a b cdef" {
		t.Fatalf("sanitizeSingleLine = %q", inline)
	}
	joined := sanitizeSingleLine("می\u200cخواهم \U0001F468\u200d\U0001F469")
	if !strings.Contains(joined, "\u200c") || !strings.Contains(joined, "\u200d") {
		t.Fatalf("sanitizeSingleLine removed legitimate joiners: %q", joined)
	}
}

func TestRedactURLAuthorityCrossesSubDelimsButNotPathQueryFragment(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct{ in, want string }{
		{"https://user:pa)ss@example.com/a", "https://[REDACTED]@example.com/a"},
		{"https://user:pa'ss@example.com/a", "https://[REDACTED]@example.com/a"},
		{"https://user:pa]ss@example.com/a", "https://[REDACTED]@example.com/a"},
		{"https://user:pa>ss@example.com/a", "https://[REDACTED]@example.com/a"},
		{"see (https://user:pass@example.com/a) end", "see (https://[REDACTED]@example.com/a) end"},
		{"https://example.com/path/@alice", "https://example.com/path/@alice"},
		{"https://example.com/path?email=a@b.com", "https://example.com/path?email=a@b.com"},
		{"https://example.com/path#a@b", "https://example.com/path#a@b"},
	} {
		if got := redactSecrets(tc.in, "", ""); got != tc.want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactBareAuthStopsAtTokenPunctuationAndKeepsProse(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct{ in, want string }{
		{"Bearer abcdef123456!", "Bearer [REDACTED]!"},
		{"Bearer abcdef123456}", "Bearer [REDACTED]}"},
		{"Bearer abcdef123456:", "Bearer [REDACTED]:"},
		{"Bearer (abc123456)", "Bearer ([REDACTED])"},
		{"Bearer [abc123456]", "Bearer [[REDACTED]]"},
		{"Basic README", "Basic README"},
		{"Bearer REDACTED", "Bearer REDACTED"},
		{"Bearer [REDACTED]", "Bearer [REDACTED]"},
		{"Basic setup instructions.", "Basic setup instructions."},
	} {
		if got := redactSecrets(tc.in, "reader", "unrelated-password"); got != tc.want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactExplicitKeywordSecretStillRedactsFollowingToken(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct{ password, in, leak string }{
		{"Basic", "Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"Bearer", "Bearer abc123456", "abc123456"},
		{"Authorization", "Authorization: Bearer abc123456", "abc123456"},
	} {
		out := redactSecrets(tc.in, "reader", tc.password)
		if strings.Contains(out, tc.leak) || strings.Contains(out, tc.password) {
			t.Fatalf("password %q input %q -> %q leaked", tc.password, tc.in, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("password %q input %q -> %q missing marker", tc.password, tc.in, out)
		}
	}
}

func TestRedactSecretStraddlingMarkerBoundaryIsStillRedacted(t *testing.T) {
	clearProxyEnv(t)
	for _, password := range []string{"]secret", "D]x", "TED]secret"} {
		in := "[REDACTED]secret"
		if password == "D]x" {
			in = "[REDACTED]x"
		}
		if password == "TED]secret" {
			in = "[REDACTED]secret"
		}
		out := redactSecrets(in, "reader", password)
		if strings.Contains(out, password) {
			t.Fatalf("password %q input %q leaked: %q", password, in, out)
		}
		if again := redactSecrets(out, "reader", password); again != out {
			t.Fatalf("password %q not idempotent: %q vs %q", password, out, again)
		}
	}
}

func TestRedactPunctuatedCredentialsCoverFullBearerValue(t *testing.T) {
	clearProxyEnv(t)
	for _, password := range []string{"abc123,def456", "abc123;def456", "abc123)def456"} {
		for _, in := range []string{"Bearer " + password, "bearer " + password, `Basic "` + password + `"`} {
			out := redactSecrets(in, "reader", password)
			for _, leak := range []string{"abc123", "def456", ",", ";", ")"} {
				if strings.Contains(out, leak) && leak != ")" && leak != "," && leak != ";" {
					t.Fatalf("password %q input %q leaked %q: %q", password, in, leak, out)
				}
			}
			if strings.Contains(out, "abc123") || strings.Contains(out, "def456") || strings.Contains(out, password) {
				t.Fatalf("password %q input %q leaked: %q", password, in, out)
			}
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("password %q input %q missing marker: %q", password, in, out)
			}
			if again := redactSecrets(out, "reader", password); again != out {
				t.Fatalf("password %q not idempotent: %q vs %q", password, out, again)
			}
		}
	}
}

func TestRedactShortSecretMarkerDoesNotReintroduceSecret(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		password string
		text     string
	}{
		{"A", `Authorization: Digest username="A", realm="example"`},
		{"A", "Authorization: Negotiate A"},
		{"A", "token A"},
		{"RED", "Authorization: Digest RED"},
		{"RED", "token RED"},
		{"REDACTED", "token REDACTED"},
		{"D", "token D"},
		{"E", "token E"},
		{"[", "token ["},
	}
	for _, tc := range cases {
		out := redactSecrets(tc.text, "reader", tc.password)
		if strings.Contains(out, tc.password) {
			t.Fatalf("password %q text %q leaked into %q", tc.password, tc.text, out)
		}
		if again := redactSecrets(out, "reader", tc.password); again != out {
			t.Fatalf("password %q not idempotent: %q vs %q", tc.password, out, again)
		}
	}
	if marker := chooseRedactionMarker([]string{"A"}); strings.Contains(marker, "A") || marker == "" {
		t.Fatalf("marker for A = %q", marker)
	}
	if marker := chooseRedactionMarker([]string{"RED"}); strings.Contains(marker, "RED") || marker == "" {
		t.Fatalf("marker for RED = %q", marker)
	}
	if marker := chooseRedactionMarker([]string{"synthetic-nextcloud-app-password"}); marker != "[REDACTED]" {
		t.Fatalf("ordinary marker changed: %q", marker)
	}
}

func TestRedactExplicitKeywordAndSchemeSecretsStillHideCredentials(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct {
		password, in, leak string
	}{
		{"Basic", "Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"Bearer", "Bearer abc123456", "abc123456"},
		{"Basic", "Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"http", "see https://user:pass@host/a", "user:pass"},
		{"https://", "see https://user:pass@host/a", "user:pass"},
		{"Negotiate", "Authorization: Negotiate abc123456", "abc123456"},
		{"Digest", "Authorization: Digest username=abc123456", "abc123456"},
	} {
		out := redactSecrets(tc.in, "reader", tc.password)
		if strings.Contains(out, tc.password) || strings.Contains(out, tc.leak) {
			t.Fatalf("password %q input %q -> %q leaked", tc.password, tc.in, out)
		}
		if !strings.Contains(out, "[") {
			t.Fatalf("password %q input %q -> %q missing marker", tc.password, tc.in, out)
		}
	}
	// A non-empty URL userinfo is redacted while an empty one stays unchanged.
	if got := redactSecrets("https://@host/a", "", ""); got != "https://@host/a" {
		t.Fatalf("empty userinfo changed: %q", got)
	}
	if got := redactSecrets("https://user:pass@host/a", "", ""); got != "https://[REDACTED]@host/a" {
		t.Fatalf("non-empty userinfo not redacted: %q", got)
	}
}

func TestCredentialTokenRuleKeepsCommonFilenamesAndRedactsCredentials(t *testing.T) {
	for _, prose := range []string{
		"guide.md", "readme.txt", "setup-guide", "plan.md", "notes/plan.md",
		"Guide.md", "README.md", "annual-report-final-draft.md", "MyCoolAppName.md",
		"GoodNews", "Authentication", "setup", "README", "REDACTED",
	} {
		if looksLikeCredentialToken(prose) {
			t.Fatalf("filename/prose %q classified as credential", prose)
		}
	}
	for _, token := range []string{
		"abc123456", "tok123", "dXNlcjpwYXNz", "AbCdEfGhIj",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc",
		"aBcDeFgHiJkLmNoPqRsTuVwXyZ",
		"abcdefghijklmnopqrst",
		"token=abc",
	} {
		if !looksLikeCredentialToken(token) {
			t.Fatalf("credential %q was not recognized", token)
		}
	}
	clearProxyEnv(t)
	for _, prose := range []string{
		"Basic guide.md", "Basic readme.txt", "Basic setup-guide", "Basic notes/plan.md",
		"Bearer guide.md", "Basic annual-report-final-draft.md",
	} {
		if got := redactSecrets(prose, "reader", "unrelated-password"); got != prose {
			t.Fatalf("common filename prose changed %q -> %q", prose, got)
		}
	}
}

func TestRedactNormalizedPasswordAndBase64Variants(t *testing.T) {
	clearProxyEnv(t)
	for _, rawPassword := range []string{
		"synthetic\u200b-nextcloud-app-password",
		"synthetic\u200d-nextcloud-app-password",
		"abc\u2060def",
		"abc\ufeffdef",
	} {
		if !validPassword(rawPassword) {
			t.Fatalf("validPassword rejected invisible-format password %q", rawPassword)
		}
		variants := []string{}
		for _, v := range []string{rawPassword, normalizeMultiline(rawPassword), stripAllFormat(rawPassword)} {
			if v == "" {
				continue
			}
			duplicate := false
			for _, seen := range variants {
				if seen == v {
					duplicate = true
					break
				}
			}
			if !duplicate {
				variants = append(variants, v)
			}
		}
		for _, variant := range variants {
			out := redactSecrets("line "+variant+" end", "reader", rawPassword)
			if strings.Contains(out, variant) || strings.Contains(out, rawPassword) || !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("password %q variant %q leaked: %q", rawPassword, variant, out)
			}
			for _, encoded := range []string{url.QueryEscape(variant), url.PathEscape(variant)} {
				if encoded == variant {
					continue
				}
				out := redactSecrets("line "+encoded+" end", "reader", rawPassword)
				if strings.Contains(out, encoded) || strings.Contains(out, variant) {
					t.Fatalf("password %q encoded variant %q leaked: %q", rawPassword, encoded, out)
				}
			}
			basic := base64.StdEncoding.EncodeToString([]byte("reader:" + variant))
			out = redactSecrets("Authorization: Basic "+basic, "reader", rawPassword)
			if strings.Contains(out, basic) || strings.Contains(out, "[REDACTED]") && strings.Contains(out, basic) {
				t.Fatalf("password %q normalized basic %q leaked: %q", rawPassword, basic, out)
			}
		}
	}

	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxy\u200buser:proxy\u200bpass@proxy.example:8080")
	out := redactSecrets("via proxyuser:proxypass and proxyuser and proxypass", "reader", "unrelated-password")
	for _, leak := range []string{"proxyuser", "proxypass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("proxy credential with invisible format leaked %q: %q", leak, out)
		}
	}

	rawPassword := "synthetic\u200b-nextcloud-app-password"
	modified, _ := parseLastModified("Tue, 10 Nov 2026 10:00:00 GMT")
	entry := digestEntry{
		Path:        "Notes/a.md",
		Item:        fileEntry{Href: "/remote.php/dav/files/reader/Notes/a.md", DisplayName: "name " + normalizeMultiline(rawPassword), ContentType: "text/markdown", LastModified: "Tue, 10 Nov 2026 10:00:00 GMT", FileID: 1},
		Kind:        "markdown",
		Modified:    modified,
		HasModified: true,
	}
	report := buildDigestReport([]digestEntry{entry}, digestArgs{Query: "notes", Kind: "all", Limit: 20}, modified, "reader", rawPassword)
	if strings.Contains(report, normalizeMultiline(rawPassword)) || strings.Contains(report, rawPassword) {
		t.Fatalf("digest report leaked normalized password: %q", report)
	}
	if !strings.Contains(report, "[REDACTED]") {
		t.Fatalf("digest report missing redaction marker: %q", report)
	}
}

func TestRedactShortProxyPasswordWithInvisibleFormatDoesNotOverRedact(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:pa\u200bss@proxy.example:8080")
	for _, text := range []string{
		"pass",
		"a pass through the notes",
		"Notes/pass.md",
		"Notes/2026/pass.txt",
		"password passphrase compass",
	} {
		if got := redactSecrets(text, "reader", "unrelated-password"); got != text {
			t.Fatalf("short proxy password variant over-redacted %q -> %q", text, got)
		}
	}
	// The raw proxy username (length >= 5) is still redacted.
	if got := redactSecrets("via proxyuser end", "reader", "unrelated-password"); strings.Contains(got, "proxyuser") {
		t.Fatalf("proxy username leaked: %q", got)
	}
	// The variant registry for proxy fragments skips short normalized forms.
	dst := map[string]struct{}{}
	addSecretVariantsMinLen(dst, "pa\u200bss", 5)
	if _, ok := dst["pa\u200bss"]; !ok {
		t.Fatal("raw variant of length >= 5 was not registered")
	}
	for _, short := range []string{"pass", url.QueryEscape("pass"), url.PathEscape("pass")} {
		if _, ok := dst[short]; ok {
			t.Fatalf("short normalized proxy variant %q was registered", short)
		}
	}
	// The user password keeps full registration even when normalization shortens it.
	full := map[string]struct{}{}
	addSecretVariants(full, "pa\u200bss")
	if _, ok := full["pass"]; !ok {
		t.Fatal("user password normalized variant was not registered")
	}
}

func TestRedactLongProxyPasswordWithInvisibleFormatStillRedactsAllVariants(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxy\u200buser:proxy\u200bpass@proxy.example:8080")
	out := redactSecrets("via proxypass and proxyuser and proxyuser:proxypass end", "reader", "unrelated-password")
	for _, leak := range []string{"proxypass", "proxyuser", "proxyuser:proxypass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("long normalized proxy credential leaked %q: %q", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("long normalized proxy credential was not redacted: %q", out)
	}
	// A proxy fragment that reaches length 5 only after cleaning is registered.
	dst := map[string]struct{}{}
	addSecretVariantsMinLen(dst, "ab\u200bcd\u200bef", 5)
	if _, ok := dst["abcdef"]; !ok {
		t.Fatal("normalized variant of length 6 was not registered")
	}
	if _, ok := dst["ab\u200bcd\u200bef"]; !ok {
		t.Fatal("raw variant of length >= 5 was not registered")
	}
}

func TestSearchKeepsCommonWordPathsWhenProxySecretIsShortAfterCleaning(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:pa\u200bss@proxy.example:8080")
	entries := []fileEntry{
		digestItem("Notes/pass.md", "pass.md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 1, 10),
		digestItem("Notes/pass.txt", "pass.txt", "text/plain", "Tue, 10 Nov 2026 10:00:00 GMT", 2, 10),
		digestItem("Notes/keep.md", "keep.md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 3, 10),
	}
	contents := map[string]string{
		"Notes/pass.md": "body pass",
		"Notes/keep.md": "body keep",
	}
	f := newPageFixtureServer(t, entries, contents)
	a := f.app()
	v, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{Query: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	want := "Notes/pass.md,Notes/pass.txt,Notes/keep.md"
	if got := strings.Join(pageRowPaths(v.Sections[0]), ","); got != want {
		t.Fatalf("common word paths were dropped: %s, want %s", got, want)
	}
	detail := withPageAction(pageUIRequest("en", 6), "detail", pageState{Query: "notes"}, map[string]string{"path": "Notes/pass.md"})
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail for Notes/pass.md: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if decodePageViewState(t, res.View).Path != "Notes/pass.md" {
		t.Fatalf("detail state = %+v", decodePageViewState(t, res.View))
	}
	raw, _ := json.Marshal(res.View)
	if !strings.Contains(string(raw), "body pass") {
		t.Fatalf("detail body was over-redacted: %s", raw)
	}
}
