package main

import (
	"errors"
	"strings"
	"testing"
)

func TestRedactURLUserInfo(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		want   string
		absent string
	}{
		{
			name:   "basic authority",
			in:     `Get "https://alice:hunter2@homebox.example/api/v1" failed`,
			want:   "https://[REDACTED]@homebox.example/api/v1",
			absent: "hunter2",
		},
		{
			name:   "password with at uses last at",
			in:     "https://user:p@ssw0rd@homebox.example/x",
			want:   "https://[REDACTED]@homebox.example/x",
			absent: "p@ssw0rd",
		},
		{
			name:   "at in path is untouched",
			in:     "https://homebox.example/path@owner",
			want:   "https://homebox.example/path@owner",
			absent: "[REDACTED]@",
		},
		{
			name:   "query terminates authority",
			in:     "https://u:p@host.example/x?a=b@c",
			want:   "https://[REDACTED]@host.example/x?a=b@c",
			absent: "p@",
		},
		{
			name:   "backslash terminates authority",
			in:     `https://u:p@host.example\path`,
			want:   `https://[REDACTED]@host.example\path`,
			absent: "p@",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactURLUserInfo(tc.in)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want substring %q", got, tc.want)
			}
			if strings.Contains(got, tc.absent) {
				t.Fatalf("secret %q remains in %q", tc.absent, got)
			}
		})
	}
}

func TestRedactAuthorizationAndProxyHeaders(t *testing.T) {
	msg := "request failed: Authorization: Bearer super-secret-token and Proxy-Authorization: Basic dXNlcjpwYXNz"
	got := redactSecrets(msg, "super-secret-token")
	if strings.Contains(got, "super-secret-token") || strings.Contains(got, "dXNlcjpwYXNz") {
		t.Fatalf("credential leaked: %s", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", got)
	}

	// Keyword matching is case-insensitive without lowercasing the message.
	upper := "AUTHORIZATION: bearer abc123"
	if got := redactHeaderValue(upper, "authorization"); strings.Contains(got, "abc123") {
		t.Fatalf("header value leaked: %q", got)
	}
}

func TestRedactTokenLiteralAndEscapedForm(t *testing.T) {
	token := "tok+with/space=end"
	msg := "url=https://host/?t=" + token + " and escaped " + "tok%2Bwith%2Fspace%3Dend"
	got := redactSecrets(msg, token)
	if strings.Contains(got, token) || strings.Contains(got, "tok%2Bwith") {
		t.Fatalf("token leaked: %s", got)
	}
}

func TestRedactionKeepsMultibyteOffsets(t *testing.T) {
	msg := "错误 error token=secret-123 日本語"
	got := redactSecrets(msg, "secret-123")
	if strings.Contains(got, "secret-123") {
		t.Fatalf("token leaked: %s", got)
	}
	if !strings.Contains(got, "日本語") {
		t.Fatalf("multibyte suffix corrupted: %q", got)
	}
}

func TestStatusRedactsAndClipsTo200(t *testing.T) {
	a := newApp()
	c := newClient("https://homebox.example", testToken)
	a.client = c
	long := strings.Repeat("x", 500) + " token " + testToken
	a.record(c, errors.New(long))
	out := a.status()
	msg, _ := out["error"].(string)
	if strings.Contains(msg, testToken) {
		t.Fatalf("status leaked token")
	}
	if len([]rune(msg)) > 200 {
		t.Fatalf("status error length=%d, want <=200", len([]rune(msg)))
	}
}
