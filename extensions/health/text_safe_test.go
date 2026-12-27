package main

import "testing"

func TestValidFreeTextWhitespace(t *testing.T) {
	if !validFreeText("water\nnote\there", true) {
		t.Fatal("newline and tab should be allowed for multiline text")
	}
	if !validFreeText("plain 123 cafe", false) {
		t.Fatal("ordinary prose should be accepted")
	}
}

func TestValidFreeTextControls(t *testing.T) {
	for _, s := range []string{"a\x00b", "a\x01b", "a\x7fb", "a\u0085b"} {
		if validFreeText(s, true) {
			t.Fatalf("control character accepted in %q", s)
		}
	}
	if validFreeText("line one\nline two", false) {
		t.Fatal("newline must be rejected for a single-line field")
	}
}

func TestValidFreeTextBidi(t *testing.T) {
	for _, s := range []string{
		"safe\u202ehidden",
		"safe\u202ahidden",
		"safe\u2066hidden",
		"safe\u061chidden",
	} {
		if validFreeText(s, true) {
			t.Fatalf("bidi formatting accepted: %q", s)
		}
	}
}
