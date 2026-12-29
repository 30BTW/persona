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

func TestRedactSecretsMatchesPercentEncodedCaseInsensitively(t *testing.T) {
	token := "ab/cd"
	for _, in := range []string{
		"token ab%2fcd",
		"token ab%2Fcd",
	} {
		out := redactSecrets(in, token)
		if strings.Contains(strings.ToLower(out), "ab%2") {
			t.Fatalf("percent-encoded secret survived in %q: %q", in, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("percent-encoded secret not redacted in %q: %q", in, out)
		}
	}
	if _, ok := safeHTTPSURL("https://example.com/a?k=ab%2fcd", token); ok {
		t.Fatal("safeHTTPSURL accepted a URL carrying a lowercase percent-encoded secret")
	}
	if u, ok := safeHTTPSURL("https://example.com/a%2fb", token); !ok || u == "" {
		t.Fatalf("safeHTTPSURL rejected an unrelated lowercase percent escape: %q %v", u, ok)
	}
	if msg := redactNetworkError("error ab%2fcd", token); strings.Contains(strings.ToLower(msg), "ab%2") {
		t.Fatalf("redactNetworkError leaked lowercase percent-encoded secret: %q", msg)
	}
	t.Setenv("HTTPS_PROXY", "http://user:ab%2Fcd@proxy.example:8080")
	if out := redactSecrets("proxy ab%2fcd", ""); strings.Contains(strings.ToLower(out), "ab%2") {
		t.Fatalf("proxy password with lowercase percent escape leaked: %q", out)
	}
	// Mixed-case escapes for a secret with multiple encoded characters.
	multi := "a/b?c"
	for _, in := range []string{"a%2fb%3Fc", "a%2Fb%3fc", "a%2fb%3fc"} {
		if out := redactSecrets("x "+in, multi); strings.Contains(strings.ToLower(out), "%2f") || strings.Contains(strings.ToLower(out), "%3f") {
			t.Fatalf("mixed percent escapes leaked in %q: %q", in, out)
		}
	}
	// A raw secret that itself contains percent escapes matches either hex case.
	if out := redactSecrets("token ab%2Fcd", "ab%2fcd"); strings.Contains(strings.ToLower(out), "ab%2fcd") {
		t.Fatalf("raw percent-escape secret leaked: %q", out)
	}
	if out := redactSecrets("token a%2Fb%3Fc", "a%2fb%3fc"); strings.Contains(strings.ToLower(out), "%2f") || strings.Contains(strings.ToLower(out), "%3f") {
		t.Fatalf("raw mixed percent-escape secret leaked: %q", out)
	}
}

func TestRedactSecretsReplacesKnownSecretsBeforeBearerRules(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token string
		in    string
	}{
		{"comma", "abc,SECRET", "Bearer abc,SECRET"},
		{"semicolon", "abc;SECRET", "Basic abc;SECRET"},
		{"quote", `abc"SECRET`, `Bearer abc"SECRET`},
		{"paren", "abc)SECRET", "Bearer abc)SECRET"},
		{"header comma", "abc,SECRET", "Authorization: Bearer abc,SECRET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := redactSecrets(tc.in, tc.token)
			if strings.Contains(out, "SECRET") || strings.Contains(out, ",SECRET") || strings.Contains(out, ";SECRET") {
				t.Fatalf("known secret leaked: %q", out)
			}
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("known secret not redacted: %q", out)
			}
		})
	}
	t.Setenv("HTTPS_PROXY", "http://user:abc,SECRET@proxy.example:8080")
	out := redactSecrets("Bearer abc,SECRET", "")
	if strings.Contains(out, "SECRET") || strings.Contains(out, "abc,") {
		t.Fatalf("proxy credential with comma leaked: %q", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("proxy credential with comma not redacted: %q", out)
	}
}
