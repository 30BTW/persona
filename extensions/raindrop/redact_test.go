package main

import (
	"net/url"
	"strings"
	"testing"
)

func TestRedactSecretsPreservesNewlinesAndHidesCredentials(t *testing.T) {
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(key, "")
	}
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.example:8080")

	token := "rd_tok/with+special=chars"
	input := strings.Join([]string{
		"first line token=" + token + " end",
		"second line Authorization: Bearer leaked-after-scheme",
		`third line Authorization: Bearer "quoted bearer secret"`,
		"fourth line Proxy-Authorization: Basic cHJveHk6c2VjcmV0",
		"fifth line X-API-Key: header-secret-val",
		"sixth line proxy user=envuser raw=p%20ss%40word decoded=p ss@word",
		"seventh line url=https://alice:p@ssword99@example.com/path?x=1",
		"eighth line access_token=plain-token-value next",
		"ninth line Basic YWxpY2U6cEBzcw== tail",
		"tenth line query=" + url.QueryEscape(token) + " path=" + url.PathEscape(token),
	}, "\n")

	got := redactSecrets(input, token)
	if strings.Count(got, "\n") != strings.Count(input, "\n") {
		t.Fatalf("redaction changed line count:\n%s", got)
	}
	for _, leaked := range []string{
		token, url.QueryEscape(token), url.PathEscape(token),
		"leaked-after-scheme", "quoted bearer secret", "cHJveHk6c2VjcmV0",
		"header-secret-val", "envuser", "p%20ss%40word", "p ss@word", "p+ss%40word",
		"p%20ss@word", "alice", "p@ssword99", "plain-token-value", "YWxpY2U6cEBzcw==",
	} {
		if leaked != "" && strings.Contains(got, leaked) {
			t.Fatalf("secret %q leaked in:\n%s", leaked, got)
		}
	}
	for _, want := range []string{"first line token=[REDACTED] end", "[REDACTED]@example.com/path?x=1", "ninth line Basic [REDACTED] tail"} {
		if !strings.Contains(got, want) {
			t.Fatalf("redacted output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\r") {
		t.Fatalf("unexpected carriage return: %q", got)
	}
}

func TestRedactURLUserInfoKeepsPathAtSign(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"proxyconnect http://alice:p@ssword99@proxy.example:8080/dir", "proxyconnect http://[REDACTED]@proxy.example:8080/dir"},
		{"GET https://host.example/users/a@b?x=1", "GET https://host.example/users/a@b?x=1"},
		{"http://user:a@b@c@proxy.example:8080", "http://[REDACTED]@proxy.example:8080"},
		{"see http://host.example/x) done", "see http://host.example/x) done"},
	}
	for _, tc := range cases {
		got := redactSecrets(tc.in, "")
		if got != tc.want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSafeHTTPSLinkRejectsUnsafeURLs(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"safe", "https://example.com/a?b=1", "https://example.com/a?b=1"},
		{"uppercase scheme normalized", "HTTPS://example.com/a?b=1", "https://example.com/a?b=1"},
		{"port", "https://example.com:8443/a", "https://example.com:8443/a"},
		{"http rejected", "http://example.com/a", ""},
		{"userinfo rejected", "https://user:pass@example.com/a", ""},
		{"userinfo only rejected", "https://user@example.com/a", ""},
		{"space rejected", "https://example.com/a b", ""},
		{"backslash rejected", "https://example.com\\a", ""},
		{"bidi rejected", "https://example.com/\u202ea", ""},
		{"zero width rejected", "https://example.com/\u200ba", ""},
		{"joiner rejected", "https://example.com/\u200da", ""},
		{"bom rejected", "https://example.com/\ufeffa", ""},
		{"bad port rejected", "https://example.com:99999/a", ""},
		{"dot host rejected", "https://./a", ""},
		{"javascript rejected", "javascript:alert(1)", ""},
		{"empty rejected", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeHTTPSLink(tc.in); got != tc.want {
				t.Fatalf("safeHTTPSLink(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCleanTextRemovesControlsAndBiDiButKeepsJoiners(t *testing.T) {
	inline := cleanInlineText("a\x00b\u202ec\u202cd\u200e\u200b\u2060\ufeff e\tf\ng\u2028h\u2029i")
	for _, bad := range []string{"\x00", "\u202e", "\u202c", "\u200e", "\u200b", "\u2060", "\ufeff", "\t", "\n", "\u2028", "\u2029"} {
		if strings.Contains(inline, bad) {
			t.Fatalf("cleanInlineText kept %q: %q", bad, inline)
		}
	}
	if !strings.Contains(inline, "abcd e f g h i") {
		t.Fatalf("cleanInlineText lost text: %q", inline)
	}

	multiline := cleanMultilineText("line one\x07\u202e\r\nline two\rline three\tend\u200b")
	if strings.Count(multiline, "\n") != 2 {
		t.Fatalf("cleanMultilineText changed newlines: %q", multiline)
	}
	for _, bad := range []string{"\x07", "\u202e", "\u200b", "\r", "\t"} {
		if strings.Contains(multiline, bad) {
			t.Fatalf("cleanMultilineText kept %q: %q", bad, multiline)
		}
	}
	if !strings.Contains(multiline, "line one\nline two\nline three end") {
		t.Fatalf("cleanMultilineText mangled lines: %q", multiline)
	}

	joined := "\U0001F468\u200d\U0001F469\u200d\U0001F467 \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"
	if got := cleanMultilineText(joined); got != joined {
		t.Fatalf("cleanMultilineText removed legitimate joiners: %q", got)
	}
}

func TestRedactionHandlesQuotedEscapedCaseAndSchemelessProxy(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "proxyuser:proxypass@proxy.example:8080")
	token := "rdCaseSecret"
	input := `access_token="abc123" password='s3cr3t' Authorization: Bearer "sec\"ret" case=RDCASESECRET proxy=proxyuser:proxypass@proxy.example:8080`
	got := redactSecrets(input, token)
	for _, leaked := range []string{"abc123", "s3cr3t", `ret"`, "sec", "RDCASESECRET", "proxyuser", "proxypass"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("secret %q leaked in: %s", leaked, got)
		}
	}
	for _, want := range []string{
		"access_token=[REDACTED]",
		"password=[REDACTED]",
		"Authorization: Bearer [REDACTED]",
		"case=[REDACTED]",
		"proxy=[REDACTED]@proxy.example:8080",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("redacted output missing %q: %s", want, got)
		}
	}
}
