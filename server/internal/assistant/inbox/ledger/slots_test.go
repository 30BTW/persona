package ledger

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A chat the user writes in is waited for until the cooldown is over, and no other chat is.
func TestAChatIsWaitedForUntilTheCooldownIsOver(t *testing.T) {
	now, minute, off := time.Now(), 60, 0
	it := &item{ID: "a", Source: "chat", Kind: "dm", Connector: &assistantwire.InboxConnector{Thread: "dm:one"}}
	other := &item{ID: "b", Source: "chat", Kind: "dm", Connector: &assistantwire.InboxConnector{Thread: "dm:two"}}
	cfg := assistantwire.InboxAgentConfig{ActiveChatCooldownSeconds: &minute}
	var chats inboxautoagent.ActiveChatTracker
	chats.Record(it.ChatKey(), now.Add(-20*time.Second), now)
	if got := chatWait(it, &chats, cfg, now); got != 40*time.Second {
		t.Fatalf("waits %v, want 40s", got)
	}
	for name, got := range map[string]time.Duration{
		"another chat":       chatWait(other, &chats, cfg, now),
		"after the cooldown": chatWait(it, &chats, cfg, now.Add(time.Minute)),
		"the cooldown off":   chatWait(it, &chats, assistantwire.InboxAgentConfig{ActiveChatCooldownSeconds: &off}, now),
		"nothing known":      chatWait(it, nil, cfg, now),
	} {
		if got != 0 {
			t.Errorf("%s: waits %v", name, got)
		}
	}
	for _, it := range []*item{it, other} {
		it.Agent = &record.InboxAgent{State: record.AgentQueued, DebounceUntil: now.Add(time.Hour)}
	}
	b, _, _ := loaded(t, it, other)
	b.EndQuiet(t.Context(), now, cfg, &chats, nil)
	if it.Agent.DebounceUntil.IsZero() || !other.Agent.DebounceUntil.IsZero() {
		t.Fatalf("while the user writes in the first chat: it waits until %v, the other until %v", it.Agent.DebounceUntil, other.Agent.DebounceUntil)
	}
	if b.EndQuiet(t.Context(), now.Add(time.Minute), cfg, &chats, nil); !it.Agent.DebounceUntil.IsZero() {
		t.Fatal("the chat still waits after the cooldown")
	}
}
