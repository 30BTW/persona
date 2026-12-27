package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedactSecretsCoversHeadersAndURLUserInfo(t *testing.T) {
	token := "0123456789abcdef"
	cases := []struct {
		name    string
		message string
	}{
		{"token", "transport failed for " + token},
		{"authorization", `Authorization: MediaBrowser Token="` + token + `"`},
		{"x-emby", "X-Emby-Token: " + token + "\n"},
		{"x-mediabrowser", "X-MediaBrowser-Token: " + token},
		{"proxy", "Proxy-Authorization: Basic dXNlcjpwYXNz"},
		{"url-userinfo", "Get \"https://user:p@ssword@jellyfin.example.com/Items?a=1\": dial error"},
		{"url-at-in-query", "Get \"https://jellyfin.example.com/Items?searchTerm=a@b\""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := redactSecrets(tc.message, token)
			if strings.Contains(out, token) {
				t.Fatalf("token leaked: %q", out)
			}
			if strings.Contains(out, "p@ssword") || strings.Contains(out, "dXNlcjpwYXNz") {
				t.Fatalf("credential leaked: %q", out)
			}
		})
	}
	// The '@' inside a query must not be treated as userinfo.
	if out := redactSecrets("https://h/Items?q=a@b", token); !strings.Contains(out, "q=a@b") {
		t.Fatalf("query @ damaged: %q", out)
	}
	// A folded rune that changes UTF-8 length before the keyword must not shift
	// a byte-based scan. U+0130 folds to a two-rune, three-byte sequence.
	msg := "\u0130 authorization: Bearer " + token
	if out := redactSecrets(msg, token); strings.Contains(out, token) {
		t.Fatalf("byte-offset scan missed header: %q", out)
	}
}

func TestValidatorsRejectSpoofingAndTraversal(t *testing.T) {
	for _, bad := range []string{
		"", "   ", "has space", "a\tb", "a\nb", "a\rb", "a\x00b",
		"bad\u202ead", "bad\u061cad", "bad\u2066id", strings.Repeat("x", 129),
		"../etc/passwd", "..\\windows",
	} {
		if validRequestID(bad) {
			t.Errorf("validRequestID accepted %q", bad)
		}
	}
	for _, good := range []string{"a", "ui-favorite:" + strings.Repeat("d", 32), strings.Repeat("x", 128)} {
		if !validRequestID(good) {
			t.Errorf("validRequestID rejected %q", good)
		}
	}
	for _, bad := range []string{"has space", "bad\u202e", strings.Repeat("d", maxDraftIDLen+1)} {
		if validDraftID(bad) {
			t.Errorf("validDraftID accepted %q", bad)
		}
	}
	if !validDraftID("") || !validDraftID(strings.Repeat("d", maxDraftIDLen)) {
		t.Error("validDraftID rejected empty or max-length id")
	}
	for _, bad := range []string{"abc def", "abc\n", "bad\u202e", strings.Repeat("k", maxTokenBytes+1)} {
		if validateToken(bad) == nil {
			t.Errorf("validateToken accepted %q", bad)
		}
	}
	if err := validateToken(""); err != nil {
		t.Errorf("empty token should mean disabled: %v", err)
	}
	for _, bad := range []string{
		"https://example.com ", "https://example.com/\u202e", "https://example.com\\x",
		"http://example.com", "https://user:pass@example.com", "not-a-url",
		"https://example.com/?x=1", "https://example.com/#f",
	} {
		if _, err := instanceURL(bad); err == nil {
			t.Errorf("instanceURL accepted %q", bad)
		}
	}
	for _, good := range []string{"https://jellyfin.example.com", "http://127.0.0.1:8096/", "https://[::1]:8096"} {
		if _, err := instanceURL(good); err != nil {
			t.Errorf("instanceURL rejected %q: %v", good, err)
		}
	}
	if !validSearchQuery("hello world") || validSearchQuery("bad\u202equery") || validSearchQuery(strings.Repeat("\u5b57", 201)) {
		t.Error("validSearchQuery boundaries wrong")
	}
}

func TestStrictJSONRejectsAmbiguousAndTrailing(t *testing.T) {
	type args struct {
		ItemID   string `json:"item_id"`
		Favorite *bool  `json:"favorite"`
	}
	for _, raw := range []string{
		`{"item_id":"x","item_id":"y","favorite":true}`,
		`{"ITEM_ID":"x","favorite":true}`,
		`{"item_id":"x","Favorite":true}`,
		`{"item_id":"x","favorite":true,"extra":1}`,
		`{"item_id":"x"} trailing`,
		`[1,2]`,
		`"string"`,
		`{"item_id":"x","favorite":true} {}`,
		"{\"item_id\":\"x\",\n\"favorite\":true,\n\"deep\":" + strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70) + `}`,
		`{"item_id":"x","favorite":true} ` + string([]byte{0xff}),
	} {
		var in args
		if err := decodeArgsObject([]byte(raw), &in); err == nil {
			t.Errorf("accepted invalid args: %s", raw)
		}
	}
	var in args
	if err := decodeArgsObject([]byte(""), &in); err != nil || in.ItemID != "" {
		t.Fatalf("empty args should decode to zero value: %v %+v", err, in)
	}
	if err := decodeArgsObject([]byte("null"), &in); err != nil {
		t.Fatalf("null args should be accepted: %v", err)
	}

	var env struct {
		Contribution string `json:"contribution"`
		Name         string `json:"name"`
	}
	if err := decodeEnvelopeObject([]byte(`{"contribution":"jellyfin","name":"x","future_field":1}`), &env); err != nil {
		t.Fatalf("additive envelope field rejected: %v", err)
	}
	for _, raw := range []string{`{"CONTRIBUTION":"jellyfin"}`, `{"contribution":"a","contribution":"b"}`, `[1]`, `null x`} {
		if err := decodeEnvelopeObject([]byte(raw), &env); err == nil {
			t.Errorf("envelope accepted invalid: %s", raw)
		}
	}
}

func TestOpenWriteStoreRejectsUnsafeContent(t *testing.T) {
	dir := t.TempDir()
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("missing file should open empty: %v", err)
	}
	path := filepath.Join(dir, "write-receipts.json")

	// Unknown field inside a receipt is rejected.
	os.WriteFile(path, []byte(`{"id1":{"key":"k","status":"done","bogus":1}}`), 0o600)
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("unknown receipt field accepted")
	}

	// Duplicate top-level key is rejected.
	os.WriteFile(path, []byte(`{"id1":{"key":"k","status":"done"},"id1":{"key":"k","status":"done"}}`), 0o600)
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("duplicate receipt key accepted")
	}

	// Top-level keys are case sensitive: "ID1" is a different valid id.
	os.WriteFile(path, []byte(`{"id1":{"key":"k","status":"done"},"ID1":{"key":"k","status":"done"}}`), 0o600)
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("case-sensitive distinct keys rejected: %v", err)
	}
	if _, ok := s.entries["id1"]; !ok {
		t.Fatal("lowercase key missing")
	}
	if _, ok := s.entries["ID1"]; !ok {
		t.Fatal("uppercase key missing")
	}

	// Invalid status and oversized content.
	os.WriteFile(path, []byte(`{"id1":{"key":"k","status":"weird"}}`), 0o600)
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("invalid status accepted")
	}
	os.WriteFile(path, []byte(`{"id1":{"key":"`+strings.Repeat("x", maxReceiptBytes)+`","status":"done"}}`), 0o600)
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("oversized receipt accepted")
	}

	// A symlink at the receipt path is refused.
	linkDir := t.TempDir()
	target := filepath.Join(linkDir, "real.json")
	os.WriteFile(target, []byte(`{}`), 0o600)
	if err := os.Symlink(target, filepath.Join(linkDir, "write-receipts.json")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Fatal("symlinked receipt file accepted")
	}
}
