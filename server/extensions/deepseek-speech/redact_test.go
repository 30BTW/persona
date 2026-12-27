package deepseekspeech

import (
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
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
