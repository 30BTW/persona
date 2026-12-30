package inboxread

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

func TestHistoricalSourceAndThreadKeys(t *testing.T) {
	const link = "https://applink.larksuite.com/client/thread/open?z=a%20b&open_chat_id=oc_example&open_thread_id=omt_example&z=%2f#original"
	m := cli.Message{MessageID: "om_example", ChatID: "oc_example", ChatType: "group", Sender: cli.Sender{ID: "ou_example_peer"}, ThreadID: "omt_example", MessageAppLink: link}
	group := &inboxGroup{key: messageKey(m), chatID: m.ChatID, threadID: m.ThreadID, latest: m, messages: []cli.Message{m}}
	c := testCollector(t, "inbox_bot_loop")
	item := c.thingForGroup(context.Background(), group, cli.AuthStatus{OpenID: "ou_example_user"})
	const key = "larkcli:chat:oc_example:thread:omt_example"
	if item.OpenURL != link || item.Thread != key {
		t.Fatalf("source = %q, thread = %q", item.OpenURL, item.Thread)
	}
	for _, thread := range []string{key, key + ":handoff:om_example"} {
		chat, topic, err := formats.ConversationIDs(thread)
		if err != nil || chat != m.ChatID || topic != m.ThreadID {
			t.Fatalf("%q decoded to %q, %q, %v", thread, chat, topic, err)
		}
	}
	if chat, ok := formats.ChatIDFromThread(key + ":release:example"); !ok || chat != m.ChatID {
		t.Fatalf("release chat = %q, %t", chat, ok)
	}
}

func TestHistoricalOptionsJSON(t *testing.T) {
	c := &Collector{docs: newDocumentInbox()}
	const empty = `{"inbox_all_chats":[],"inbox_exclude_chats":[],"inbox_exclude_direct_chats":false,"documents":[],"wiki_spaces":[],"owned_all_comments":false,"triage_rules":""}`
	if got := string(c.Options()); got != empty {
		t.Fatalf("defaults = %s", got)
	}
	initial, err := json.Marshal(InboxOptions{ReleaseCardRules: []ReleaseCardRule{exampleReleaseRule()}, OwnerPromiseGroups: []string{"oc_z", "oc_a"}, OwnerPromiseModel: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetOptions(initial); err != nil {
		t.Fatal(err)
	}
	before := string(c.Options())
	const update = `{"inbox_all_chats":[" z ","a"],"inbox_exclude_chats":["d","c"],"document_links":[{"url":"b"},{"url":"a"}],"wiki_spaces":["z","a","z"],"triage_rules":"  check  ","future":42}`
	const release = `"release_card_rules":[{"bot_id":"cli_example","bot_id_type":"app_id","host":"releases.example.com","path":"/workspaces/{scope}/releases/{id}","platform":"example","site":"region-a"}]`
	const owner = `"owner_promise_groups":["oc_a","oc_z"],"owner_promise_model":true`
	const stored = `{"document_links":[{"url":"b"},{"url":"a"}],"future":42,"inbox_all_chats":[" z ","a"],"inbox_exclude_chats":["d","c"],` + owner + "," + release + `,"triage_rules":"  check  ","wiki_spaces":["z","a","z"]}`
	raw, publish, err := c.PrepareOptions([]byte(update))
	if err != nil || string(raw) != stored || string(c.Options()) != before {
		t.Fatalf("prepared = %s, err = %v, current = %s", raw, err, c.Options())
	}
	publish()
	const want = "{" + release + `,"inbox_all_chats":["a","z"],` + owner + `,"inbox_exclude_chats":["c","d"],"inbox_exclude_direct_chats":false,"documents":["a","b"],"wiki_spaces":["a","z"],"owned_all_comments":false,"triage_rules":"check"}`
	if got := string(c.Options()); got != want {
		t.Fatalf("published = %s", got)
	}
}
