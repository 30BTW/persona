package botguard

import (
	"strings"
	"testing"
)

// Key construction: deterministic for replies (parent + purpose + content), random for unanchored sends, always within
// the gateway's 50-char cap.
func TestReplyAndSendUUIDKeys(t *testing.T) {
	if got := ReplyUUID("om_1", "c", "card-a", false); got != ReplyUUID("om_1", "c", "card-a", false) {
		t.Fatalf("reply uuid is not deterministic: %q", got)
	}
	distinct := []string{
		ReplyUUID("om_1", "c", "a", false),
		ReplyUUID("om_2", "c", "a", false),
		ReplyUUID("om_1", "f", "a", false),
		ReplyUUID("om_1", "c", "b", false),
		SendUUID(),
		SendUUID(),
	}
	seen := map[string]bool{}
	for _, u := range distinct {
		if len(u) > MaxUUID || seen[u] {
			t.Fatalf("bad or colliding uuid %q (len %d)", u, len(u))
		}
		seen[u] = true
	}
	longID := strings.Repeat("om_long", 20)
	long := ReplyUUID(longID, "c", "x", false)
	if len(long) != MaxUUID || !strings.HasPrefix(long, "r:"+longID[:MaxUUID-2-2-12]) {
		t.Fatalf("long parent uuid = %q (len %d)", long, len(long))
	}
}

// A reply into the parent's thread has its own key: the same parent and content as a plain reply must not be dropped
// by the gateway as a repeat. Not in a thread, the key is byte for byte what it was before the flag existed.
func TestReplyUUIDThreadFlag(t *testing.T) {
	plain, thread := ReplyUUID("om_1", "c", "card-a", false), ReplyUUID("om_1", "c", "card-a", true)
	if plain == thread {
		t.Fatalf("a thread reply shares the plain reply's key %q", plain)
	}
	if thread != ReplyUUID("om_1", "c", "card-a", true) {
		t.Fatalf("the thread key is not deterministic: %q", thread)
	}
	if len(thread) > MaxUUID {
		t.Fatalf("thread key %q is %d long", thread, len(thread))
	}
	if long := ReplyUUID(strings.Repeat("om_long", 20), "c", "x", true); len(long) != MaxUUID {
		t.Fatalf("long parent thread key %q is %d long", long, len(long))
	}
	// Keys fixed from the code before the flag (r:<parent>:<kind><first 6 bytes of sha256(content), hex>).
	for _, c := range []struct{ parent, kind, content, want string }{
		{"om_1", "c", "card-a", "r:om_1:cd022eae1f8ee"},
		{"om_9", "t", "hello", "r:om_9:t2cf24dba5fb0"},
	} {
		if got := ReplyUUID(c.parent, c.kind, c.content, false); got != c.want {
			t.Errorf("not in a thread: %q, want %q", got, c.want)
		}
	}
}
