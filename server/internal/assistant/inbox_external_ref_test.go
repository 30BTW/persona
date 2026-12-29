//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestInboxExternalReferenceOnIngest(t *testing.T) {
	for _, tc := range []struct {
		name, source, via string
		thing             connector.InboxThing
		mail              *record.InboxMail
		ref               w.ExternalRef
		events            []string
	}{
		{"Feishu topic", "feishu", "", connector.InboxThing{Thread: "oc_group", Last: "8",
			OpenURL: "https://applink.feishu.cn/client/thread/open?open_chat_id=oc_group&open_thread_id=omt_topic",
			Extra:   &connector.ThingExtra{Lark: json.RawMessage(`{"feed_id":"oc_group","account_id":2,"reply_to":"om_message"}`)}}, nil,
			w.ExternalRef{Provider: "lark", Channel: "2", Container: inboxview.ExternalNode("chat", "oc_group"), Item: inboxview.ExternalNode("thread", "omt_topic")}, []string{"om_message"}},
		{"Lark CLI topic", "larkcli", "", connector.InboxThing{Thread: "larkcli:chat:oc_group:thread:omt_topic", Last: "om_message"}, nil,
			w.ExternalRef{Provider: "lark", Container: inboxview.ExternalNode("chat", "oc_group"), Item: inboxview.ExternalNode("thread", "omt_topic")}, []string{"om_message"}},
		{"Lark chat", "lark", "", connector.InboxThing{Thread: "oc_group", Last: "17",
			Extra: &connector.ThingExtra{Lark: json.RawMessage(`{"feed_id":"oc_group","account_id":1}`)}}, nil,
			w.ExternalRef{Provider: "lark", Container: inboxview.ExternalNode("chat", "oc_group")}, []string{"17"}},
		{"GitHub through another source", "sub_test", "github", connector.InboxThing{Thread: "Example/Web#17",
			URL:  "https://www.github.com/Example/Web/pull/17#issuecomment-42",
			Last: `gh-message:{"at":"2026-11-25T00:00:00Z","ids":["comment:42","review:51"]}#7`}, nil,
			w.ExternalRef{Provider: "github", Container: inboxview.ExternalNode("repository", "example/web"), Item: inboxview.ExternalNode("pull_request", "17")}, []string{"comment:42", "review:51"}},
		{"Mail mailbox and thread", "mail", "", connector.InboxThing{}, &record.InboxMail{AccountID: "work", Mailbox: "INBOX", Thread: "abc123", MessageID: "<example@example.com>"},
			w.ExternalRef{Provider: "mail", Channel: "work", Container: inboxview.ExternalNode("mailbox", "INBOX"), Item: inboxview.ExternalNode("thread", "abc123")}, []string{"message:example@example.com"}},
		{"Mail account thread", "mail", "", connector.InboxThing{Last: "41"}, &record.InboxMail{AccountID: "work", Thread: "abc123", Generation: 2},
			w.ExternalRef{Provider: "mail", Channel: "work", Item: inboxview.ExternalNode("thread", "abc123")}, []string{"uid:2:41"}},
		{"Subscription", "sub_test", "", connector.InboxThing{Thread: "sub:sub_test:article/17", Last: "entry-34"}, nil,
			w.ExternalRef{Provider: "subscription", Container: inboxview.ExternalNode("source", "sub_test"), Item: inboxview.ExternalNode("item", "article/17")}, []string{"entry-34"}},
		{"Push", "webhook", "", connector.InboxThing{Thread: "alerts", Last: "event/22"}, nil,
			w.ExternalRef{Provider: "webhook", Container: inboxview.ExternalNode("source", "webhook"), Item: inboxview.ExternalNode("item", "alerts")}, []string{"event/22"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &record.InboxItem{Source: tc.source, Mail: tc.mail, Last: tc.thing.Last}
			if tc.thing.Extra != nil {
				source.SetBlocks(it, tc.thing.Extra)
			}
			source.SetPath(it, tc.via, tc.thing)
			path := []w.ExternalRef{tc.ref}
			parent := tc.ref
			if parent.Item != (w.ExternalRefNode{}) && parent.Container != (w.ExternalRefNode{}) {
				parent.Item = w.ExternalRefNode{}
				path = append(path, parent)
			}
			if tc.ref.Item != (w.ExternalRefNode{}) || tc.ref.Container != (w.ExternalRefNode{}) {
				path = append(path, w.ExternalRef{Provider: tc.ref.Provider, Channel: tc.ref.Channel})
			}
			if !slices.Equal(it.ExternalPath, path) || !slices.Equal(source.EventIDs(it), tc.events) {
				t.Fatalf("path = %+v, events = %v", it.ExternalPath, source.EventIDs(it))
			}
		})
	}
}
