package main

import (
	"strings"
	"testing"
)

func TestRedactURLUserInfoHandlesAtInPasswordAndPath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
		bad  []string
	}{
		{
			name: "at in password",
			in:   "proxyconnect http://alice:p@ssword99@proxy.example:8080/dir",
			want: "proxyconnect http://[REDACTED]@proxy.example:8080/dir",
			bad:  []string{"p@ssword99", "ssword99", "alice"},
		},
		{
			name: "at in path preserved",
			in:   "GET https://host.example/users/a@b?x=1",
			want: "GET https://host.example/users/a@b?x=1",
			bad:  []string{"[REDACTED]"},
		},
		{
			name: "multiple at in password",
			in:   "http://user:a@b@c@proxy.example:8080",
			want: "http://[REDACTED]@proxy.example:8080",
			bad:  []string{"a@b", "c@", "user"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactURLUserInfo(tc.in)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			for _, leak := range tc.bad {
				if strings.Contains(got, leak) {
					t.Fatalf("leaked %q in %q", leak, got)
				}
			}
		})
	}
}

func TestRedactURLUserInfoKeepsTrailingPunctuationOnce(t *testing.T) {
	got := redactURLUserInfo("see http://host.example/x) done")
	if strings.Count(got, ")") != 1 {
		t.Fatalf("punctuation duplicated/lost: %q", got)
	}
	if !strings.Contains(got, "http://host.example/x)") {
		t.Fatalf("path and punctuation changed: %q", got)
	}
}
