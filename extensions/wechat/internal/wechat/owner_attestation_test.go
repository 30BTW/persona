package wechat

import (
	"context"
	"net/http"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
)

// newOwnerAttestationBot is a bot bound to the owner, with the fake iLink transport and a client that matches the
// bound credentials.
func newOwnerAttestationBot(t *testing.T, hub *testHub) (*Bot, *ilink.Client, ilink.Credentials) {
	t.Helper()
	f := newFakeILink(t)
	creds := ilink.Credentials{Token: "tok-owner", BotID: "bot@im.bot", UserID: owner, BaseURL: ilink.AuthOrigin}
	bot := New(Options{
		Hub:  hub,
		Lang: "en",
		NewClient: func(base, token string) (*ilink.Client, error) {
			return ilink.New(ilink.Options{BaseURL: base, Token: token, HTTP: &http.Client{Transport: f}})
		},
	}, &memSecrets{})
	c, err := bot.opt.NewClient(creds.BaseURL, creds.Token)
	if err != nil {
		t.Fatal(err)
	}
	bot.mu.Lock()
	bot.loaded = true
	bot.client = c
	bot.st.Creds = &creds
	bot.mu.Unlock()
	return bot, c, creds
}

// The bound owner's verified message is handed to the hub with the owner attestation; strangers and the previous
// owner after a rebind never reach the hub, so no attestation can be attached to them.
func TestOwnerAttestationAndIdentityGating(t *testing.T) {
	ctx := context.Background()

	t.Run("owner message is attested", func(t *testing.T) {
		hub := &testHub{}
		bot, c, creds := newOwnerAttestationBot(t, hub)
		bot.handle(ctx, c, creds, ilink.Message{
			ID: "m-owner", From: creds.UserID, ContextToken: "ctx-owner", Text: "/stop",
		})
		got := hub.all()
		if len(got) != 1 {
			t.Fatalf("hub got %d messages, want 1: %+v", len(got), got)
		}
		if got[0].Owner == nil || !*got[0].Owner {
			t.Fatalf("owner message Owner = %v, want an explicit true", got[0].Owner)
		}
	})

	t.Run("stranger message never reaches the hub", func(t *testing.T) {
		hub := &testHub{}
		bot, c, creds := newOwnerAttestationBot(t, hub)
		bot.handle(ctx, c, creds, ilink.Message{
			ID: "m-stranger", From: "stranger@im.wechat", Text: "hi",
		})
		if got := hub.all(); len(got) != 0 {
			t.Fatalf("stranger message reached the hub: %+v", got)
		}
	})

	t.Run("old owner after rebind is not forwarded", func(t *testing.T) {
		hub := &testHub{}
		bot, _, credsA := newOwnerAttestationBot(t, hub)

		// A second WeChat account scans and becomes the bound owner.
		credsB := ilink.Credentials{
			Token: "tok-new", BotID: "bot@im.bot", UserID: "owner-b@im.wechat", BaseURL: ilink.AuthOrigin,
		}
		bot.bound(ctx, credsB)
		cB, err := bot.opt.NewClient(credsB.BaseURL, credsB.Token)
		if err != nil {
			t.Fatal(err)
		}
		bot.mu.Lock()
		bot.client = cB
		bot.mu.Unlock()

		bot.handle(ctx, cB, credsB, ilink.Message{
			ID: "m-old-owner", From: credsA.UserID, Text: "still here?",
		})
		got := hub.all()
		if len(got) != 0 {
			t.Fatalf("old owner's message reached the hub after rebind: %+v", got)
		}
	})
}
