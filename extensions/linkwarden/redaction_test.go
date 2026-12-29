package main

import (
	"strings"
	"testing"
)

func TestRedactSecretsCoversAuthSchemesAndPreservesNewlines(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		want      string
		forbidden []string
	}{
		{
			name:      "negotiate scheme",
			in:        "Authorization: Negotiate TlRMTVNTUAABAAAAB4IIog==",
			want:      "Authorization: [REDACTED]",
			forbidden: []string{"Negotiate", "TlRMTVNTUAABAAAAB4IIog"},
		},
		{
			name:      "digest parameters",
			in:        `Authorization: Digest username="Mufasa", realm="x", response="deadbeef"`,
			want:      "Authorization: [REDACTED]",
			forbidden: []string{"Mufasa", "deadbeef", "realm"},
		},
		{
			name:      "header value next line",
			in:        "Authorization:\nsecret123\nnext line",
			want:      "Authorization:\n[REDACTED]\nnext line",
			forbidden: []string{"secret123"},
		},
		{
			name:      "bearer next line",
			in:        "Bearer\nsecret123",
			want:      "Bearer\n[REDACTED]",
			forbidden: []string{"secret123"},
		},
		{
			name:      "header scheme next line",
			in:        "Authorization: Bearer\nsecret123\nnext",
			want:      "Authorization: [REDACTED]\n[REDACTED]\nnext",
			forbidden: []string{"secret123"},
		},
		{
			name:      "same line header keeps next line",
			in:        "Authorization: Bearer abc123\nnext line",
			want:      "Authorization: [REDACTED]\nnext line",
			forbidden: []string{"abc123"},
		},
		{
			name:      "same line bearer keeps next line",
			in:        "Bearer abc123\nnext line",
			want:      "Bearer [REDACTED]\nnext line",
			forbidden: []string{"abc123"},
		},
		{
			name:      "same line basic keeps next line",
			in:        "Basic dXNlcjpwYXNz\nnext line",
			want:      "Basic [REDACTED]\nnext line",
			forbidden: []string{"dXNlcjpwYXNz"},
		},
		{
			name:      "multiline note header line",
			in:        "line one\nAuthorization: Bearer tok\nline three\nline four",
			want:      "line one\nAuthorization: [REDACTED]\nline three\nline four",
			forbidden: []string{"tok"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := redactSecrets(tc.in, "")
			if out != tc.want {
				t.Fatalf("redactSecrets(%q) = %q, want %q", tc.in, out, tc.want)
			}
			if got, want := strings.Count(out, "\n"), strings.Count(tc.in, "\n"); got != want {
				t.Fatalf("newlines changed: got %d want %d in %q", got, want, out)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(out, bad) {
					t.Fatalf("output leaks %q: %q", bad, out)
				}
			}
		})
	}
}

func TestRedactURLUserinfoHandlesSubDelims(t *testing.T) {
	for _, in := range []string{
		"See https://alice:p,w@example.com/x",
		"See https://alice:p;w@example.com/x",
		"See https://alice:p)w@example.com/x",
		"See https://alice:p'w@example.com/x",
		"See https://alice:p]w@example.com/x",
	} {
		out := redactSecrets(in, "")
		if strings.Contains(out, "alice") || strings.Contains(out, "p,w") || strings.Contains(out, "p;w") ||
			strings.Contains(out, "p)w") || strings.Contains(out, "p'w") || strings.Contains(out, "p]w") {
			t.Fatalf("userinfo leaked for %q: %q", in, out)
		}
		if !strings.Contains(out, "https://[REDACTED]@example.com/x") {
			t.Fatalf("unexpected redaction for %q: %q", in, out)
		}
	}
	if out := redactNetworkError("Get https://alice:p,w@example.com/x failed", ""); strings.Contains(out, "alice") || strings.Contains(out, "p,w") {
		t.Fatalf("redactNetworkError leaked sub-delim userinfo: %q", out)
	}
}

func TestRedactProxyEnvSchemeLessAndShortKeys(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "alice:s3cret@proxy.example:8080")
	t.Setenv("HTTP_PROXY", "http://bob:p,ass@proxy.example:8080")
	out := redactSecrets("proxy alice:s3cret@proxy.example:8080 and bob:p,ass@proxy.example:8080", "")
	for _, leak := range []string{"alice", "s3cret", "bob", "p,ass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("scheme-less proxy credentials leaked %q: %q", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]@proxy.example:8080") {
		t.Fatalf("scheme-less proxy credentials not redacted: %q", out)
	}

	// A short key that is a substring of the default marker must not survive
	// inside the marker or inside literal marker-like content.
	for _, in := range []string{"x", "[REDACTED]", "Authorization: Bearer A", "literal [REDACTED] text"} {
		out := redactSecrets(in, "A")
		if strings.Contains(out, "A") {
			t.Fatalf("short key survived in %q: %q", in, out)
		}
	}
	if out := redactSecrets("token "+testKey, testKey); !strings.Contains(out, "[REDACTED]") || strings.Contains(out, testKey) {
		t.Fatalf("long key redaction changed: %q", out)
	}
}
