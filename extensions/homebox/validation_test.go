package main

import (
	"strings"
	"testing"
)

func TestValidRequestIDContract(t *testing.T) {
	valid := []string{"req-1", "ui-create:" + strings.Repeat("d", maxDraftIDLen), "0123456789"}
	for _, id := range valid {
		if !validRequestID(id) {
			t.Fatalf("valid request id rejected: %q", id)
		}
	}
	invalid := []string{
		"",
		strings.Repeat("x", 129),
		" leading",
		"trailing ",
		"has space",
		"bad\nid",
		"bad\x00id",
		"bad\u202eid",
		"bad\u200eid",
		"bad\u061cid",
		"bad\xffid",
	}
	for _, id := range invalid {
		if validRequestID(id) {
			t.Fatalf("invalid request id accepted: %q", id)
		}
	}
}

func TestDraftIDContract(t *testing.T) {
	if !validDraftID("") {
		t.Fatal("empty draft should be valid for non-write states")
	}
	if !validDraftID(strings.Repeat("a", maxDraftIDLen)) {
		t.Fatal("draft at prefix headroom rejected")
	}
	for _, id := range []string{strings.Repeat("a", maxDraftIDLen+1), "a b", "a\tb", "a\u202eb", "a\u061cb"} {
		if validDraftID(id) {
			t.Fatalf("invalid draft id accepted: %q", id)
		}
	}
}

func TestValidateTokenContract(t *testing.T) {
	if err := validateToken(""); err != nil {
		t.Fatalf("empty token should mean disabled: %v", err)
	}
	good := "homebox_api_key_ABC-123.456"
	if err := validateToken(good); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	for _, bad := range []string{"tok\nX: y", "tok space", "tok\u202e", "tok\u061c", strings.Repeat("t", 1025)} {
		if err := validateToken(bad); err == nil {
			t.Fatalf("unsafe token accepted: %q", bad)
		}
	}
}

func TestInstanceURLContract(t *testing.T) {
	good := []string{"https://homebox.example", "http://127.0.0.1:7745/", "https://[::1]:7745"}
	for _, raw := range good {
		if _, err := instanceURL(raw); err != nil {
			t.Fatalf("valid url %q rejected: %v", raw, err)
		}
	}
	bad := []string{
		"http://homebox.example",
		"https://user:pass@homebox.example",
		"not-a-url",
		"https://homebox.example?q=1",
		"https://homebox.example/#frag",
		`https://homebox.example\path`,
		"https://homebox.example/\n",
		"https://homebox.exa\u202emple",
		"",
	}
	for _, raw := range bad {
		if _, err := instanceURL(raw); err == nil {
			t.Fatalf("invalid url accepted: %q", raw)
		}
	}
}

func TestSearchQueryContract(t *testing.T) {
	if !validSearchQuery("tablet case") {
		t.Fatal("normal spaced query rejected")
	}
	for _, q := range []string{"a\tb", "a\nb", "a\u202eb", strings.Repeat("字", 201)} {
		if validSearchQuery(q) {
			t.Fatalf("invalid query accepted: %q", q)
		}
	}
}
