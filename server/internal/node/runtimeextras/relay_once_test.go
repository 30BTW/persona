package runtimeextras

import (
	"testing"
)

func TestResolveAssistantDedupKey(t *testing.T) {
	if got := ResolveAssistantDedupKey("s1", "relay-1", "client-1"); got != "s1\x00relay-1" {
		t.Fatalf("ResolveAssistantDedupKey(s1, once, client) = %q, want s1's relay-1", got)
	}
	if got := ResolveAssistantDedupKey("s1", "", "client-1"); got != "s1\x00client-1" {
		t.Fatalf("ResolveAssistantDedupKey(s1, '', client) = %q, want s1's client-1", got)
	}
	if a, b := ResolveAssistantDedupKey("s1", "relay-1", ""), ResolveAssistantDedupKey("s2", "relay-1", ""); a == b {
		t.Fatalf("the same once_id to two conversations shares the key %q: the second one's message would not go in", a)
	}
	if got := ResolveAssistantDedupKey("s1", "", ""); got != "" {
		t.Fatalf("ResolveAssistantDedupKey(s1, '', '') = %q, want empty", got)
	}
}
