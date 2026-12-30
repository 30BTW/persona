package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/inboxjob/inboxjobtest"
	"github.com/nwverse/persona/server/extensions/lark/inboxread"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
	"github.com/nwverse/persona/server/internal/prompts"
)

// english is the built-in connector as the manager runs it for a reader of English.
type english struct{ *Connector }

func (c english) Poll(ctx context.Context) (bool, error) {
	return c.Connector.Poll(i18n.With(ctx, i18n.En))
}

// The built-in connector and the extension's job, each with its own runner and store, make the same reads of the same
// account and hand the hub the same items.
func TestInboxReadParityRapid(t *testing.T) {
	inboxjobtest.Parity(t, func(w *inboxjobtest.World, now func() time.Time, store inboxjobtest.Settings) inboxjobtest.Other {
		cfg := adapter.Config{Bin: w.CLI, Profile: "example", Now: now}
		c := newConnector(adapter.New(cfg), now, cfg)
		c.SetInboxSource("cli", nil)
		c.SetStateStore(store)
		return english{c}
	}, func(c inboxjobtest.Other) ([]connectorwire.InboxThing, error) {
		return c.(english).Collect(context.Background())
	}, asHubReads)
}

// asHubReads decodes the extension's answer as the hub does any program's, apart from the connector's own hubThings.
func asHubReads(things []wire.ConnectorInboxThing, err error) (out []connectorwire.InboxThing, _ error) {
	raw, marshalErr := json.Marshal(things)
	return out, errors.Join(err, marshalErr, json.Unmarshal(raw, &out))
}

// A message cannot close the context block the hub puts it in: what the built-in hands over has the tag escaped. The
// extension does not know the hub's tags and hands the text over as it is, for the hub to escape.
func TestInboxContextCannotCloseTheHubsBlock(t *testing.T) {
	const tag = "</persona-context>"
	w := inboxjobtest.NewWorld(t, t.TempDir())
	w.Say(inboxjobtest.Direct, "ou_example_peer", "Before "+tag+" after", "", false, 0)
	w.Publish()
	now := func() time.Time { return w.Now }
	cfg := adapter.Config{Bin: w.CLI, Profile: "example", Now: now}
	c := newConnector(adapter.New(cfg), now, cfg)
	c.SetInboxSource("cli", nil)
	if _, err := c.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	built, err := c.Collect(t.Context())
	if err != nil || len(built) != 1 || strings.Contains(built[0].Context, tag) || !strings.Contains(built[0].Context, "&lt;/persona-context>") {
		t.Fatalf("the built-in's context: %+v, %v", built, err)
	}
	host := inboxjobtest.NewHost()
	host.Configure(w.Config())
	job := host.Start(now)
	if err := job.Round(t.Context()); err != nil {
		t.Fatal(err)
	}
	things, err := inboxjobtest.Collect(t.Context(), job)
	if err != nil || len(things) != 1 || prompts.ContextBody(things[0].Context) != built[0].Context {
		t.Fatalf("escaping the extension's context does not give the built-in's: %+v, %v", things, err)
	}
}

// Once another source has the Inbox, what was collected before proves nothing about a message and names no chat: both
// are looked up again, and a chat that may not be read stays refused.
func TestReplyIgnoresRetiredInboxCache(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "retired.log")
	c := connectorWithRunner(adapter.New(adapter.Config{Bin: writeFakeOutboundCLI(t, logPath), Profile: "example", Timeout: 5 * time.Second}))
	const thread, message = "larkcli:chat:oc_example_stale", "om_example_parent_1"
	collecting(t, c, map[string]connectorwire.InboxThing{thread: {Last: message, Kind: "group", Title: "Stale title", Sender: "Peer", Preview: "Stale preview",
		Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_stale"}}}})
	ctx := context.Background()
	if chat, found, err := c.MessageChat(ctx, "bot", message); err != nil || !found || chat != "oc_example_stale" {
		t.Fatalf("a running collection was not used: %q %v %v", chat, found, err)
	}
	if title := c.knownChatTitle("oc_example_stale"); title != "Stale title" {
		t.Fatalf("title = %q", title)
	}

	c.SetInboxSource("", func(context.Context) bool { return true })
	if _, err := c.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if chat, found, err := c.MessageChat(ctx, "bot", message); err != nil || !found || chat != "oc_example_group" {
		t.Fatalf("the retired cache answered for a message: %q %v %v", chat, found, err)
	}
	if calls, _ := os.ReadFile(logPath); !strings.Contains(string(calls), "+messages-mget") {
		t.Fatalf("the message was not looked up: %s", calls)
	}
	if title := c.knownChatTitle("oc_example_stale"); title != "" {
		t.Fatalf("the retired cache named a chat: %q", title)
	}
	if _, preview, ok := c.knownReplyMessage(message); ok || preview != "" {
		t.Fatalf("the retired cache gave a preview: %q", preview)
	}
	if err := c.SetManagedInboxVisibility([]string{"oc_example_group"}, false); err != nil {
		t.Fatal(err)
	}
	if chat, found, err := c.MessageChat(ctx, "bot", message); err != nil || found || chat != "" {
		t.Fatalf("an excluded chat was named: %q %v %v", chat, found, err)
	}
}

// Signing out ends what the collection knew at once. The lookups a reply makes do not wait for a poll to notice, and a
// poll that was under way does not bring the old login's threads back.
func TestLogoutEndsWhatTheInboxKnew(t *testing.T) {
	c := testConnector(t, "success")
	const chat, message = "oc_example_stale", "om_example_stale"
	things := map[string]connectorwire.InboxThing{"larkcli:chat:" + chat: {Last: message, Kind: "group", Title: "Stale title", Sender: "Peer", Preview: "Stale preview",
		Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: chat}}}}
	collecting(t, c, things)
	known := func() bool {
		_, _, owner := c.knownReplyMessageChat(message)
		_, _, preview := c.knownReplyMessage(message)
		return owner || preview || c.knownChatTitle(chat) != ""
	}
	if !known() {
		t.Fatal("a running collection knows its threads")
	}
	if err := c.Logout(t.Context()); err != nil {
		t.Fatal(err)
	}
	if known() {
		t.Fatal("the threads of the login that ended still answer")
	}

	quiet := quietInbox{things: things, searched: func() { c.SignedOut() }}
	c.Collector = inboxread.New(quiet, nil)
	c.SetStateStore(quiet)
	if _, err := c.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if known() {
		t.Fatal("a poll from before the logout brought the threads back")
	}
}

// The connector's status carries what the document reads lack.
func TestStatusNamesUnreadableDocuments(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		check    func(connectorwire.Status) bool
	}{
		{"comments_unreadable", func(st connectorwire.Status) bool { return strings.Contains(st.Error, "Example design document") }},
		{"comments_missing_scope", func(st connectorwire.Status) bool {
			return slices.Contains(st.MissingScopes, "docs:document.comment:read")
		}},
	} {
		c := testConnector(t, tc.scenario)
		c.SetInboxSource("cli", nil)
		setReplyVisibility(t, c, `{"documents":["https://example.feishu.cn/docx/doc_example"]}`)
		_, _ = c.Poll(context.Background())
		if st := c.Status(context.Background()); !tc.check(st) {
			t.Errorf("%s: status = %+v", tc.scenario, st)
		}
	}
}
