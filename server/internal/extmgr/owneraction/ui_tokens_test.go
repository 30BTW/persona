package owneraction

import (
	"testing"
	"time"
)

func TestUITokens(t *testing.T) {
	var tokens UITokens
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	a := tokens.Issue("ext-a", now)
	if a == "" || a == tokens.Issue("ext-a", now) {
		t.Fatal("tokens must be distinct")
	}
	if tokens.Consume("ext-b", a, now) {
		t.Fatal("another extension spent the token")
	}
	if !tokens.Consume("ext-a", a, now.Add(UITokenFor-time.Second)) {
		t.Fatal("a fresh token was refused")
	}
	if tokens.Consume("ext-a", a, now) {
		t.Fatal("a token was used twice")
	}
	late := tokens.Issue("ext-a", now)
	if tokens.Consume("ext-a", late, now.Add(UITokenFor)) {
		t.Fatal("an expired token was accepted")
	}
	if tokens.Consume("ext-a", "", now) {
		t.Fatal("an empty token was accepted")
	}
}
