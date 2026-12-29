package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestNormalizeBeforeRedactReassemblesSplitCredentials(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	secret := "ntn_split_secret_1234567890"
	splitters := []string{"\u200b", "\u202e", "\u200d", "\ufeff", "\x01", "\u2066", " ", "\n", "\t"}
	for _, sp := range splitters {
		split := secret[:4] + sp + secret[4:10] + sp + secret[10:]
		out := redactSecrets("Title "+split+" tail", secret)
		if strings.Contains(out, "ntn_") || strings.Contains(out, "split") || strings.Contains(out, "secret") {
			t.Fatalf("splitter %q leaked token: %q", sp, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("splitter %q produced no redaction marker: %q", sp, out)
		}
		if strings.ContainsAny(out, "\u200b\u202e\u200d\ufeff\x01\u2066") {
			t.Fatalf("splitter %q survived normalization: %q", sp, out)
		}
		if sp == "\n" && strings.Contains(out, "\n") {
			t.Fatalf("newline splitter left raw newline in single-line output: %q", out)
		}
	}

	proxySplit := "https://proxy\u200buser:proxy\u202epass@proxy.example:8080/x"
	out := redactSecrets("dial "+proxySplit+" failed", secret)
	for _, leak := range []string{"proxyuser", "proxypass", "proxy\u200buser", "proxy\u202epass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("proxy credential %q leaked: %q", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]@proxy.example:8080") {
		t.Fatalf("proxy userinfo not redacted: %q", out)
	}

	for _, tc := range []struct {
		in, leak string
	}{
		{"Authorization: Bearer abc\u200bdef", "abcdef"},
		{"Authorization: Bearer abc\ndef", "abcdef"},
		{"Proxy-Authorization: Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"X-API-Key: key\u200bvalue", "keyvalue"},
		{"X-API-Key: key value", "value"},
	} {
		out := redactSecrets(tc.in, secret)
		if strings.Contains(out, tc.leak) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("auth header %q not redacted: %q", tc.in, out)
		}
	}

	out = redactSecrets("https://alice:top\u200bsecret@example.com/path", secret)
	if strings.Contains(out, "alice") || strings.Contains(out, "topsecret") || !strings.Contains(out, "[REDACTED]@example.com/path") {
		t.Fatalf("url userinfo not redacted: %q", out)
	}
	out = redactSecrets("https://alice:top\nsecret@proxy.example:8080/path", secret)
	if strings.Contains(out, "alice") || strings.Contains(out, "top") || !strings.Contains(out, "[REDACTED]@proxy.example:8080/path") {
		t.Fatalf("split url userinfo not redacted: %q", out)
	}
	if got := redactSecrets("dial https://api.notion.com/v1 failed", secret); got != "dial https://api.notion.com/v1 failed" {
		t.Fatalf("plain url was altered: %q", got)
	}
}

func TestRedactSecretsMultilinePreservesLineBreaksAndNormalizes(t *testing.T) {
	secret := "ntn_multi_secret_abc123"
	in := "line1\nntn_multi\u200b_secret_abc123\nline3\u202e\x01"
	out := redactSecretsMultiline(in, secret)
	if strings.Count(out, "\n") != 2 {
		t.Fatalf("line breaks lost: %q", out)
	}
	newlineSplit := redactSecretsMultiline("line1\nntn_multi\nsecret_abc123\nline3", secret)
	if strings.Contains(newlineSplit, "ntn_") || strings.Contains(newlineSplit, "secret_abc") || !strings.Contains(newlineSplit, "[REDACTED]") || !strings.Contains(newlineSplit, "line3") {
		t.Fatalf("newline-split multiline credential leaked: %q", newlineSplit)
	}
	if strings.Contains(out, "ntn_") || strings.Contains(out, "multi") || strings.Contains(out, "\u202e") || strings.Contains(out, "\x01") {
		t.Fatalf("multiline text kept unsafe content: %q", out)
	}
	if !strings.Contains(out, "line1") || !strings.Contains(out, "line3") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("multiline redaction result unexpected: %q", out)
	}
}

func TestSafeNotionURLRejectsCredentialsAndNormalizes(t *testing.T) {
	secret := "ntn_url_secret_987654"
	okCases := map[string]string{
		"https://www.notion.so/Page-1":      "https://www.notion.so/Page-1",
		"HTTPS://www.notion.so/page-1":      "https://www.notion.so/page-1",
		"https://example.notion.site/notes": "https://example.notion.site/notes",
		"https://www.notion.so/pa\u202ege":  "https://www.notion.so/page",
		"https://www.notion.so/pa\u200bge":  "https://www.notion.so/page",
	}
	for in, want := range okCases {
		got, ok := safeNotionURL(in, secret)
		if !ok || got != want {
			t.Fatalf("safeNotionURL(%q) = (%q, %v), want (%q, true)", in, got, ok, want)
		}
	}
	bad := []string{
		"",
		"https://user:pass@www.notion.so/page-1",
		"https://user\u200b:pass@www.notion.so/page-1",
		"https://user\u200b@www.notion.so/page-1",
		"https://www.notion.so/page-1?token=" + secret,
		"https://www.notion.so/page-1?token=ntn_url\u200b_secret_987654",
		"http://www.notion.so/page-1",
		"https://evil.example.com/page-1",
		"https://www.notion.so.evil.example/page-1",
		"https://evilnotion.so/page-1",
		"https://www.notion.so:443/page-1",
		"https://www.notion.so\\@evil.example/page-1",
		"https://www.notion.so/path with space",
	}
	for _, in := range bad {
		if got, ok := safeNotionURL(in, secret); ok {
			t.Errorf("safeNotionURL(%q) = (%q, true), want rejected", in, got)
		}
	}
}

func TestTransportErrorsRedactSplitCredentialsAndKeepErrorChain(t *testing.T) {
	secret := "ntn_transport_secret_445566"
	c := newClient("https://api.notion.com/v1", secret)
	splitSecret := secret[:8] + "\u200b" + secret[8:]
	c.http.Transport = secretLeakingTransport{
		err: fmt.Errorf("proxy https://alice:top\u200bsecret@proxy.example:8080 rejected Bearer %s and %s", splitSecret, secret),
	}
	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("err = %v, want errors.Is(errUnavailable)", err)
	}
	for _, leak := range []string{secret, "ntn_", "transport_secret", "topsecret", "alice:top"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("returned error leaked %q: %s", leak, err.Error())
		}
		if stErr, _ := a.status()["error"].(string); strings.Contains(stErr, leak) {
			t.Errorf("status error leaked %q: %s", leak, stErr)
		}
	}

	cancel := newClient("https://api.notion.com/v1", secret)
	cancel.http.Transport = secretLeakingTransport{err: fmt.Errorf("request failed: %w with %s", context.Canceled, secret)}
	aCancel := &app{client: cancel, receipts: newWriteStore("")}
	_, err = aCancel.callTool(t.Context(), "notion_search", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected canceled transport error")
	}
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled transport error chain lost: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("canceled transport error leaked secret: %s", err.Error())
	}
}

func TestSearchAndReadNormalizeThenRedactOutputs(t *testing.T) {
	splitTitle := "Search " + testSecret[:6] + "\u200b" + testSecret[6:] + "\u202e"
	page := notionPage{
		ID: "page-s", Object: "page",
		URL:            "https://user:pass@www.notion.so/s",
		LastEditedTime: "2026-12-28T00:00:00Z",
		Properties:     map[string]json.RawMessage{"title": mustRawJSON(map[string]any{"title": []map[string]string{{"plain_text": splitTitle}}})},
	}
	f := newListFake(t, map[string]notionList[notionPage]{"": {
		Results: []notionPage{page}, HasMore: true, NextCursor: ptrString("next-cursor"),
	}})
	f.setPage("page-s", page)
	f.setBlocks("page-s", notionList[block]{Results: []block{
		textBlock("b1", "paragraph", "Body "+testSecret[:6]+"\u200b"+testSecret[6:]+"\u202e"),
	}})
	a := f.app()
	search, err := a.callTool(t.Context(), "notion_search", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testSecret, "synthetic", "user:pass", "\u200b", "\u202e"} {
		if strings.Contains(search, leak) {
			t.Fatalf("notion_search leaked %q:\n%s", leak, search)
		}
	}
	for _, want := range []string{"[REDACTED]", "URL: none", "next-cursor"} {
		if !strings.Contains(search, want) {
			t.Fatalf("notion_search missing %q:\n%s", want, search)
		}
	}
	read, err := a.callTool(t.Context(), "notion_read", json.RawMessage(`{"id":"page-s"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testSecret, "synthetic", "user:pass", "\u200b", "\u202e"} {
		if strings.Contains(read, leak) {
			t.Fatalf("notion_read leaked %q:\n%s", leak, read)
		}
	}
	for _, want := range []string{"[REDACTED]", "URL: none", "Body [REDACTED]"} {
		if !strings.Contains(read, want) {
			t.Fatalf("notion_read missing %q:\n%s", want, read)
		}
	}
}

func TestURLUserinfoRedactsParenthesisAndSchemelessProxyCredentials(t *testing.T) {
	out := redactSecrets("see https://alice:p)ass@example.com/x", "")
	if strings.Contains(out, "alice") || strings.Contains(out, "p)ass") || !strings.Contains(out, "[REDACTED]@example.com/x") {
		t.Fatalf("parenthesis userinfo not redacted: %q", out)
	}
	t.Setenv("HTTPS_PROXY", "user:pass@proxy:8080")
	out = redactSecrets(`invalid proxy address "user:pass@proxy:8080": parse failed`, "")
	if strings.Contains(out, "user:pass") || !strings.Contains(out, "[REDACTED]@proxy:8080") {
		t.Fatalf("schemeless proxy credentials not redacted: %q", out)
	}
	t.Setenv("HTTPS_PROXY", "user2:pass2@proxy\x01")
	out = redactSecrets("invalid proxy address \"user2:pass2@proxy\x01\": parse failed", "")
	if strings.Contains(out, "user2:pass2") || !strings.Contains(out, "[REDACTED]@proxy") {
		t.Fatalf("unparseable proxy credentials not redacted: %q", out)
	}
}

func TestInvisibleFillersSplitCredentialsAndRedact(t *testing.T) {
	for _, sp := range []string{"\u2800", "\u3164", "\uffa0", "\u115f", "\ufe0f"} {
		out := redactSecrets("Title ntn_"+sp+"abc12345 tail", "")
		if strings.Contains(out, "ntn_") || strings.Contains(out, "abc12345") || strings.Contains(out, sp) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("filler %q leaked generic token: %q", sp, out)
		}
		split := testSecret[:6] + sp + testSecret[6:]
		out = redactSecrets("Title "+split, testSecret)
		if strings.Contains(out, testSecret) || strings.Contains(out, "synthetic") || strings.Contains(out, sp) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("filler %q leaked configured secret: %q", sp, out)
		}
	}
}

func TestAuthHeaderAndNotionTokenWhitespaceSplitsRedact(t *testing.T) {
	for _, tc := range []struct {
		in   string
		leak string
	}{
		{"Authorization: Bearer a\nbcdefgh", "bcdefgh"},
		{"Proxy-Authorization: Basic d XNlcjpwYXNz", "XNlcjpwYXNz"},
		{"ntn_abcd efgh", "efgh"},
		{"secret_abcd efgh", "efgh"},
	} {
		out := redactSecrets(tc.in, "")
		if strings.Contains(out, tc.leak) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("whitespace-split %q not fully redacted: %q", tc.in, out)
		}
	}
}

func TestShortProxyCredentialsDoNotCorruptOrdinaryText(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://u:pw@proxy.example:8080")
	if got := redactSecrets("hello world", ""); got != "hello world" {
		t.Fatalf("short proxy parts corrupted ordinary text: %q", got)
	}
	out := redactSecrets("dial http://u:pw@proxy.example:8080", "")
	if strings.Contains(out, "u:pw") || !strings.Contains(out, "[REDACTED]@proxy.example:8080") {
		t.Fatalf("short proxy userinfo not redacted: %q", out)
	}
}

func TestSafeNotionURLRejectsPercentEncodedSecretsAndFormatChars(t *testing.T) {
	secret := "synthetic-notion-secret"
	bad := []string{
		"https://www.notion.so/x?t=ntn%5Fabc12345",
		"https://www.notion.so/x?t=%73ynthetic-notion-secret",
		"https://www.notion.so/a%E2%80%AEb",
		"https://www.notion.so/a%0Ab",
		"https://www.notion.so/a%5Cb",
		"https://www.notion.so/a%20b",
	}
	for _, in := range bad {
		if got, ok := safeNotionURL(in, secret); ok {
			t.Errorf("safeNotionURL(%q) = (%q, true), want rejected", in, got)
		}
	}
	if got, ok := safeNotionURL("https://www.notion.so/page%2D1", secret); !ok || !strings.HasPrefix(got, "https://www.notion.so/page") {
		t.Fatalf("safe percent-encoded hyphen URL = (%q, %v)", got, ok)
	}
}

func TestCrossBlockCredentialSplitRedactedInDetailMarkdownAndRead(t *testing.T) {
	page := testPage("page-split", "Split note", "2026-12-28T00:00:00Z", "https://www.notion.so/split")
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: []notionPage{page}}})
	f.setPage("page-split", page)
	f.setBlocks("page-split", notionList[block]{Results: []block{
		textBlock("b1", "paragraph", "Part one "+testSecret[:6]),
		textBlock("b2", "paragraph", testSecret[6:]+" part two"),
	}})
	a := f.app()
	detail, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-split", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	checkViewNoLeak(t, detail, testSecret[:6], testSecret[6:], testSecret)
	if findComponent(detail, func(c wire.Component) bool {
		return c.Type == wire.ComponentCode && !strings.Contains(c.Text, "[REDACTED]")
	}) != nil {
		t.Fatalf("markdown export did not redact cross-block credential: %+v", markdownSection(detail))
	}
	read, err := a.callTool(t.Context(), "notion_read", json.RawMessage(`{"id":"page-split"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testSecret[:6], testSecret[6:], testSecret} {
		if strings.Contains(read, leak) {
			t.Fatalf("notion_read leaked cross-block credential %q:\n%s", leak, read)
		}
	}
	if !strings.Contains(read, "[REDACTED]") {
		t.Fatalf("notion_read missing redaction marker:\n%s", read)
	}
}

func TestBareBearerAndBasicDoNotRedactOrdinaryProse(t *testing.T) {
	for _, in := range []string{
		"Basic setup instructions for onboarding",
		"Basic concepts of Go",
		"bearer of news",
		"Basic authentication guide",
		"Bearer token refresh",
		"Basic concepts.",
	} {
		if got := redactSecrets(in, ""); got != in {
			t.Fatalf("ordinary prose %q was altered to %q", in, got)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"Bearer abc123", "Bearer [REDACTED]"},
		{"bearer abc123", "bearer [REDACTED]"},
		{"Basic dXNlcjpwYXNz", "Basic [REDACTED]"},
		{"Basic abcdef123456", "Basic [REDACTED]"},
		{"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig", "Bearer [REDACTED]"},
		{"Basic " + strings.Repeat("a", 20), "Basic [REDACTED]"},
	} {
		if got := redactSecrets(tc.in, ""); got != tc.want {
			t.Fatalf("bare credential %q -> %q, want %q", tc.in, got, tc.want)
		}
	}
	mixed := "Basic setup instructions follow. Bearer abc123 then Basic concepts."
	want := "Basic setup instructions follow. Bearer [REDACTED] then Basic concepts."
	if got := redactSecrets(mixed, ""); got != want {
		t.Fatalf("mixed prose and credential -> %q, want %q", got, want)
	}
	// Header forms with a colon keep redacting the whole value, including spaces.
	for _, tc := range []struct {
		in   string
		leak []string
	}{
		{"Authorization: Bearer abc def", []string{"abc", "def"}},
		{"Proxy-Authorization: Basic d XNlcjpwYXNz", []string{"XNlcjpwYXNz"}},
		{"X-API-Key: key value", []string{"key", "value"}},
	} {
		got := redactSecrets(tc.in, "")
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("header form %q missing marker: %q", tc.in, got)
		}
		for _, leak := range tc.leak {
			if strings.Contains(got, leak) {
				t.Fatalf("header form %q leaked %q: %q", tc.in, leak, got)
			}
		}
	}
}

func TestPercentEncodedCredentialsMatchCaseInsensitively(t *testing.T) {
	token := "tok_ab/cd12345"
	for _, in := range []string{
		"see tok_ab%2Fcd12345",
		"see tok_ab%2fcd12345",
		"see tok_ab%2fcd12345 and more",
		"%74%6f%6b%5f%61%62%2f%63%64%31%32%33%34%35",
	} {
		out := redactSecrets(in, token)
		if strings.Contains(out, "tok_") || strings.Contains(out, "cd12345") || strings.Contains(out, "b%2") || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("percent-encoded token not redacted (%q): %q", in, out)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://user:ab%2Fcd@proxy.example:8080")
	for _, in := range []string{"password ab%2fcd here", "password ab%2Fcd here", "password ab%2fcd"} {
		out := redactSecrets(in, "")
		if strings.Contains(out, "ab%2") || strings.Contains(out, "cd here") || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("percent-encoded proxy password not redacted (%q): %q", in, out)
		}
	}
}
