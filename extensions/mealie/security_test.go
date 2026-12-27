package main

import (
	"errors"
	"strings"
	"testing"
)

func TestHardeningImportURLRejectsControlBackslashAndBidi(t *testing.T) {
	for _, raw := range []string{
		"https://example.com\\@evil.test/path",
		"https://example.com/path‮",
		"https://example.com/a\tb",
		"https://example.com/a b",
		"https://user:pass@example.com/",
	} {
		if _, err := publicImportURL(raw); err == nil {
			t.Fatalf("accepted unsafe import URL %q", raw)
		}
	}
	if _, err := publicImportURL("https://recipes.example.com/dinner"); err != nil {
		t.Fatal(err)
	}
}

func TestHardeningStatusRedactsCredentials(t *testing.T) {
	a := newApp()
	a.client.token = "secret-token"
	a.mu.Lock()
	a.lastErr = errors.New("fetch failed: https://user:pass@example.com/path?token=secret-token")
	a.mu.Unlock()

	msg, _ := a.status()["error"].(string)
	if msg == "" {
		t.Fatal("missing error message")
	}
	if strings.Contains(msg, "pass") || strings.Contains(msg, "secret-token") || strings.Contains(msg, "user:") {
		t.Fatalf("status leaked credentials: %q", msg)
	}
	if len([]rune(msg)) > 200 {
		t.Fatalf("status error is %d runes, want at most 200", len([]rune(msg)))
	}
}

func TestHardeningRedactionKeepsMultibyteOffsetsAndCoversHeaders(t *testing.T) {
	token := "İsecret-token"
	raw := "transport failed for https://example.test/path?" + token +
		" Authorization: Bearer " + token +
		" Proxy-Authorization: Basic dXNlcjpwYXNz"
	got := redactSecrets(raw, token)
	if strings.Contains(got, token) {
		t.Fatalf("token leaked: %q", got)
	}
	if strings.Contains(got, "dXNlcjpwYXNz") {
		t.Fatalf("proxy credential leaked: %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("redaction marker missing: %q", got)
	}
}

func TestHardeningRedactionUserInfoWithAtInPassword(t *testing.T) {
	got := redactSecrets("https://user:p@ss@example.com/path?x=1", "")
	if strings.Contains(got, "p@ss") || strings.Contains(got, "user:") {
		t.Fatalf("userinfo leaked: %q", got)
	}
}
