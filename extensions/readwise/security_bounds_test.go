package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArticleTextRejectsOversizedHTMLBeforeParsing(t *testing.T) {
	_, err := articleText(strings.Repeat("a", maxArticleHTMLBytes+1))
	if err == nil {
		t.Fatal("oversized HTML was parsed")
	}
}

func TestOpenWriteStoreRejectsOversizedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "write-receipts.json")
	if err := os.WriteFile(path, make([]byte, maxReceiptBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("oversized receipt file was accepted")
	}
}

func TestRedactSecretsKeepsMultibyteOffsetsSafe(t *testing.T) {
	token := "İsecret-token"
	raw := "transport failed for https://example.test/path?" + token + " Authorization: Token " + token
	got := redactSecrets(raw, token)
	if strings.Contains(got, token) {
		t.Fatalf("token leaked: %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("redaction marker missing: %q", got)
	}
}
