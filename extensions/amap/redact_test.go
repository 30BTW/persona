package main

import (
	"strings"
	"testing"
)

func TestAuditHeaderRedactionSkipsSchemeAndKeepsOrdinaryText(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("all_proxy", "")

	tests := []struct {
		name   string
		input  string
		secret string
		want   string
	}{
		{
			name:   "authorization bearer non-config key",
			input:  "Authorization: Bearer other-tok-123",
			secret: "other-tok-123",
			want:   "Authorization: Bearer ***",
		},
		{
			name:   "proxy authorization basic",
			input:  "Proxy-Authorization: Basic dXNlcjpw",
			secret: "dXNlcjpw",
			want:   "Proxy-Authorization: Basic ***",
		},
		{
			name:   "standalone bearer",
			input:  "Bearer solo-tok",
			secret: "solo-tok",
			want:   "Bearer ***",
		},
		{
			name:  "authorization sentence is unchanged",
			input: "authorization failed",
			want:  "authorization failed",
		},
		{
			name:  "basic sentence is unchanged",
			input: "basic error",
			want:  "basic error",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := redactSecrets(tc.input, "configured-key")
			if tc.secret != "" && strings.Contains(got, tc.secret) {
				t.Fatalf("secret %q remains in %q", tc.secret, got)
			}
			if got != tc.want {
				t.Fatalf("redactSecrets(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestAuditURLUserInfoParentheses(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		secret string
		want   string
	}{
		{
			name:   "parenthesized proxy URL",
			input:  "proxy(https://user:secret@host.example):foo@bar",
			secret: "secret",
			want:   "proxy(https://***@host.example):foo@bar",
		},
		{
			name:   "parenthesis inside password",
			input:  "https://user:sec)ret@host.example",
			secret: "sec)ret",
			want:   "https://***@host.example",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := redactURLUserInfo(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("secret %q remains in %q", tc.secret, got)
			}
			if got != tc.want {
				t.Fatalf("redactURLUserInfo(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
