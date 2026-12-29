package wecom

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
)

func wecomTextMessage(t *testing.T, id, userID, text string) api.Message {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"msgid":    id,
		"aibotid":  "bot-1",
		"chatid":   "chat-1",
		"chattype": api.ChatSingle,
		"from":     map[string]string{"userid": userID},
		"msgtype":  api.KindText,
		"text":     map[string]string{"content": text},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := api.ParseMessage(body)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The paired owner's verified message is handed to the hub with the owner attestation; strangers and the previous
// owner after a rebind never reach the hub, so no attestation can be attached to them.
func TestOwnerAttestationAndIdentityGating(t *testing.T) {
	ctx := context.Background()

	t.Run("owner message is attested", func(t *testing.T) {
		hub := &memHub{}
		b, gen := newPairedWeComBot(t, hub)
		m := wecomTextMessage(t, "m-owner", ownerID, "/stop")
		if ok := b.forward(ctx, nil, gen, m); !ok {
			t.Fatal("forward returned false for the owner message")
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
		b, gen := newPairedWeComBot(t, hub)
		b.handle(ctx, nil, gen, wecomTextMessage(t, "m-stranger", "user-stranger", "hi"))
		if got := hub.messages(); len(got) != 0 {
			t.Fatalf("stranger message reached the hub: %+v", got)
		}
	})

	t.Run("old owner after rebind is not forwarded", func(t *testing.T) {
		hub := &memHub{}
		b, gen := newPairedWeComBot(t, hub)

		// A different user pairs as the new owner on a new session generation.
		b.mu.Lock()
		b.st.Owner = &owner{UserID: "user-new", PairedAt: time.Now()}
		b.advanceGenLocked()
		genNew := b.sessionGen
		b.mu.Unlock()
		if genNew == gen {
			t.Fatal("rebind did not advance the session generation")
		}

		b.handle(ctx, nil, genNew, wecomTextMessage(t, "m-old-owner", ownerID, "still here?"))
		if got := hub.messages(); len(got) != 0 {
			t.Fatalf("old owner's message reached the hub after rebind: %+v", got)
		}
	})
}
