package prompts

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestNodeRecoveryWakeIsAutomatedSource: the manager's node-recovery wake is injected into the Agent's conversation
// after a long outage and must never be inferred as the owner's own decision reply (#node-recovery-decision).
func TestNodeRecoveryWakeIsAutomatedSource(t *testing.T) {
	texts := []string{
		"[Node recovery] Host node devbox reconnected after 32m offline. Your task and any background commands may have been interrupted. Verify local state and continue.",
		"[Node recovery] Target node devbox rebooted and reconnected after 32m offline. Your job may have been interrupted. Check the remote state and continue.",
	}
	want := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Node recovery"}
	for _, text := range texts {
		if got := AutomatedDeliverySource(text); !equalSource(got, want) {
			t.Fatalf("AutomatedDeliverySource(%q) = %+v, want %+v", text, got, want)
		}
		item := proto.Item{Role: "user", Kind: proto.KindText, Text: text}
		if got := ItemSource(item); !equalSource(got, want) {
			t.Fatalf("ItemSource(%q) = %+v, want %+v", text, got, want)
		}
	}
}

func equalSource(a, b *proto.MessageSource) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && a.Title == b.Title
}
