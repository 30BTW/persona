package claude

import (
	"testing"
	"time"
)

// A prepared takeover authorizes exactly one confirmation attempt for the
// matching session. A wrong session's token is not consumed, and an expired
// matching attempt is consumed and refused.
func TestTakeoverBookOneShotAndIDBound(t *testing.T) {
	book := NewTakeoverBook[string]()
	base := time.Unix(1_700_000_100, 0)
	book.Put("token", "session-a", "plan", base, time.Minute)

	if _, ok := book.Take("token", "session-b", base.Add(time.Second)); ok {
		t.Fatal("a token was accepted for another session")
	}
	plan, ok := book.Take("token", "session-a", base.Add(time.Second))
	if !ok || plan != "plan" {
		t.Fatalf("matching take = %q, %v", plan, ok)
	}
	if _, ok := book.Take("token", "session-a", base.Add(2*time.Second)); ok {
		t.Fatal("the same token authorized a second attempt")
	}

	book.Put("expired", "session-a", "old", base, time.Second)
	if _, ok := book.Take("expired", "session-a", base.Add(2*time.Second)); ok {
		t.Fatal("an expired plan was accepted")
	}
	if book.Len() != 0 {
		t.Fatalf("expired matching attempt was not consumed: %d plans left", book.Len())
	}
}
