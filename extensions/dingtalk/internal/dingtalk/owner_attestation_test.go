package dingtalk

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
)

func newAttestationBot(t *testing.T, hub *memHub) (*Bot, uint64) {
	t.Helper()
	store := &memStore{}
	raw, err := json.Marshal(state{
		ClientID:     "app-1",
		ClientSecret: "sec-1",
		Owner:        &owner{StaffID: "staff-1", Name: "Alice", PairedAt: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	store.data = raw
	b := New(Options{Hub: hub}, store)
	if err := b.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	gen := b.sessionGen
	b.mu.Unlock()
	return b, gen
}

func dingTalkTextMessage(id, staffID, nick, text string) api.Message {
	m := api.Message{
		ID:               id,
		ConversationType: api.ConversationSingle,
		SenderStaffID:    staffID,
		SenderNick:       nick,
		Kind:             api.KindText,
	}
	m.Text.Content = text
	return m
}

// The paired owner's verified message is handed to the hub with the owner attestation; strangers and the previous
// owner after a rebind never reach the hub, so no attestation can be attached to them.
func TestOwnerAttestationAndIdentityGating(t *testing.T) {
	ctx := context.Background()

	t.Run("owner message is attested", func(t *testing.T) {
		hub := &memHub{}
		b, gen := newAttestationBot(t, hub)
		if settled := b.handle(ctx, nil, gen, dingTalkTextMessage("m-owner", "staff-1", "Alice", "/stop")); !settled {
			t.Fatal("handle did not settle the owner message")
		}
		got := hub.messages()
		if len(got) != 1 {
			t.Fatalf("hub got %d messages, want 1: %+v", len(got), got)
		}
		if got[0].Owner == nil || !*got[0].Owner {
			t.Fatalf("owner message Owner = %v, want an explicit true", got[0].Owner)
		}
	})

	t.Run("stranger message never reaches the hub", func(t *testing.T) {
		hub := &memHub{}
		b, gen := newAttestationBot(t, hub)
		b.handle(ctx, nil, gen, dingTalkTextMessage("m-stranger", "staff-stranger", "Bob", "hi"))
		if got := hub.messages(); len(got) != 0 {
			t.Fatalf("stranger message reached the hub: %+v", got)
		}
	})

	t.Run("old owner after rebind is not forwarded", func(t *testing.T) {
		hub := &memHub{}
		b, gen := newAttestationBot(t, hub)

		// A different staff member pairs as the new owner on a new session generation.
		b.mu.Lock()
		b.st.Owner = &owner{StaffID: "staff-2", Name: "Carol", PairedAt: time.Now()}
		b.sessionGen++
		genNew := b.sessionGen
		b.mu.Unlock()
		if genNew == gen {
			t.Fatal("rebind did not advance the session generation")
		}

		b.handle(ctx, nil, genNew, dingTalkTextMessage("m-old-owner", "staff-1", "Alice", "still here?"))
		if got := hub.messages(); len(got) != 0 {
			t.Fatalf("old owner's message reached the hub after rebind: %+v", got)
		}
	})
}
