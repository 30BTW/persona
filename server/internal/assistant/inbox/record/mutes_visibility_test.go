package record

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// What an item can be muted by, for each kind of source.
func TestMutesOf(t *testing.T) {
	for name, c := range map[string]struct {
		it   *InboxItem
		want string
	}{
		"feishu dm":    {&InboxItem{Source: "lark", Title: "Han Meimei", Sender: "Han Meimei", Lark: &assistantwire.InboxLark{FeedID: "f1", SenderID: "u1"}}, "[{chat f1 Han Meimei}]"},
		"feishu group": {&InboxItem{Source: "lark", Title: "Weekend hike", Sender: "Tom", Lark: &assistantwire.InboxLark{FeedID: "f3", IsGroup: true, SenderID: "u-tom"}}, "[{chat f3 Weekend hike} {sender u-tom Tom}]"},
		"feishu doc":   {&InboxItem{Source: "lark", Lark: &assistantwire.InboxLark{FeedID: "f9"}, Doc: &assistantwire.InboxDoc{}}, "[]"},
		"mail":         {&InboxItem{Source: "mail", Mail: &InboxMail{From: assistantwire.MailAddress{Name: "", Email: "shop@example.com"}}}, "[{sender shop@example.com shop@example.com}]"},
		"connector": {&InboxItem{Source: "github", Connector: &assistantwire.InboxConnector{Tags: []connector.Tag{
			{Key: connector.TagRepo, Value: "example-org/example-repo", Name: "example-org/example-repo"},
			{Key: connector.TagBranch, Value: "main"}, {Key: connector.TagSender, Value: "alice", Name: "alice"}}}},
			"[{repo example-org/example-repo example-org/example-repo} {sender alice alice}]"},
		"larkcli chat and sender": {&InboxItem{Source: "larkcli", Connector: &assistantwire.InboxConnector{Tags: []connector.Tag{
			{Key: connector.TagChat, Value: "oc_example_chat", Name: "Example Chat"},
			{Key: connector.TagSender, Value: "ou_example_sender", Name: "Example Sender"}}}},
			"[{chat oc_example_chat Example Chat} {sender ou_example_sender Example Sender}]"},
		// a subscription's row (#5306): its sender, never the subscription itself (turning it off is that)
		"subscription": {&InboxItem{Source: "sub_x", Connector: &assistantwire.InboxConnector{Tags: []connector.Tag{
			{Key: "source", Value: "sub_x", Name: "Notices"}, {Key: connector.TagSender, Value: "office", Name: "Office"}}}},
			"[{sender office Office}]"},
	} {
		if got := fmt.Sprint(MutesOf(c.it)); got != c.want && !(c.want == "[]" && got == "[]") {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// The mute menu's chat entry is named by where the item happens (the chat's name), the title only when there is none:
// what it mutes by (tag and value) does not change.
func TestMutesOfWhere(t *testing.T) {
	it := &InboxItem{Source: "lark", Title: "Latest message", Where: "Example Group", Lark: &assistantwire.InboxLark{FeedID: "f1"}}
	if got := fmt.Sprint(MutesOf(it)); got != "[{chat f1 Example Group}]" {
		t.Fatalf("mutes: %s", got)
	}
	it.Where = ""
	if got := fmt.Sprint(MutesOf(it)); got != "[{chat f1 Latest message}]" {
		t.Fatalf("without a where the title names the chat: %s", got)
	}
}

func TestVisibilityMatches(t *testing.T) {
	newItem := func(chat string, direct bool) *InboxItem {
		return &InboxItem{Source: "lark", Kind: "dm", Lark: &assistantwire.InboxLark{FeedID: chat, IsGroup: !direct}}
	}
	cfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"synthetic-private"}}
	directCfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, DirectChats: true}
	for _, tc := range []struct {
		name string
		item *InboxItem
		cfg  *assistantwire.InboxVisibilityConfig
		want bool
	}{
		{"unlisted dm", newItem("synthetic-work-dm", true), cfg, false},
		{"listed group", newItem("synthetic-private", false), cfg, true},
		{"direct switch dm", newItem("synthetic-work-dm", true), directCfg, true},
		{"direct switch group", newItem("synthetic-group", false), directCfg, false},
		{"unknown lark chat type", &InboxItem{Source: "lark", Kind: "dm"}, directCfg, true},
		{"nil config", newItem("synthetic-private", true), nil, false},
	} {
		if got := tc.item.VisibilityMatches(tc.cfg); got != tc.want {
			t.Fatalf("%s: VisibilityMatches=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestVisibilityMatchesAmbiguousChatIDsFailClosed(t *testing.T) {
	chat := func(id string) connector.Tag { return connector.Tag{Key: connector.TagChat, Value: id} }
	newItem := func(tags ...connector.Tag) *InboxItem {
		return &InboxItem{Source: "example", Kind: "group", Connector: &assistantwire.InboxConnector{Tags: tags}}
	}
	cfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"example"}, Chats: []string{"synthetic-private"}}
	for _, tc := range []struct {
		name string
		item *InboxItem
		cfg  *assistantwire.InboxVisibilityConfig
		want bool
	}{
		{"allowed then excluded", newItem(chat("synthetic-allowed"), chat("synthetic-private")), cfg, true},
		{"allowed then empty", newItem(chat("synthetic-allowed"), chat(" \t ")), cfg, true},
		{"empty then allowed", newItem(chat(" \t "), chat("synthetic-allowed")), cfg, true},
		{"excluded then allowed", newItem(chat("synthetic-private"), chat("synthetic-allowed")), cfg, true},
		{"conflicting unlisted ids", newItem(chat("synthetic-one"), chat("synthetic-two")), cfg, true},
		{"whitespace only id", newItem(chat(" \t ")), cfg, true},
		{"whitespace around excluded id", newItem(chat(" synthetic-private ")), cfg, true},
		{"duplicate normalized allowed id", newItem(chat("synthetic-allowed"), chat(" synthetic-allowed ")), cfg, false},
		{"conflict with controls off", newItem(chat("synthetic-one"), chat("synthetic-two")),
			&assistantwire.InboxVisibilityConfig{Sources: []string{"example"}}, false},
		{"whitespace Lark id", &InboxItem{Source: "lark", Lark: &assistantwire.InboxLark{FeedID: " \t "}},
			&assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"synthetic-private"}}, true},
	} {
		if got := tc.item.VisibilityMatches(tc.cfg); got != tc.want {
			t.Errorf("%s: VisibilityMatches() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestVisibilityExcludedForBatchWithoutChatID(t *testing.T) {
	cfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"acme"}, Chats: []string{"synthetic-private"}}
	it := &InboxItem{Source: "acme", Kind: "group"}
	if !it.IsVisibilityExcluded(cfg) {
		t.Fatal("a selected batch without a verifiable chat id was assumed to be outside the explicit list")
	}
}
