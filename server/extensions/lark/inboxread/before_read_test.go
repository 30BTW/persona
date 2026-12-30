package inboxread

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

// textReader is a signed-in login that counts the reads whose answer has the text of messages.
type textReader struct {
	Reader
	chat    cli.Chat
	refused error
	texts   int
	asked   int
}

func (*textReader) AuthStatus(context.Context) (cli.AuthStatus, error) {
	return cli.AuthStatus{LoggedIn: true, OpenID: "ou_example_user"}, nil
}

func (r *textReader) GetChat(context.Context, string) (cli.Chat, error) {
	r.asked++
	return r.chat, r.refused
}

func (r *textReader) SearchMessages(context.Context, string, cli.SearchOptions) (cli.MessagePage, error) {
	r.texts++
	return cli.MessagePage{}, nil
}

func (r *textReader) ListMessages(context.Context, string, string, string, int) (cli.MessagePage, error) {
	r.texts++
	return cli.MessagePage{}, nil
}

// A search of one named chat answers with its messages, so whether the chat may be read is settled first: for an exact
// replay and for the owner's promises alike.
func TestNamedChatIsCheckedBeforeItsMessagesAreSearched(t *testing.T) {
	const chat = "oc_example_chat"
	direct := `{"inbox_exclude_direct_chats":true,"owner_promise_groups":["` + chat + `"]}`
	for _, tc := range []struct {
		name, options string
		managed       []string
		chat          cli.Chat
		refused       error
		read          bool
		asked         bool
	}{
		{name: "no controls", options: `{"owner_promise_groups":["` + chat + `"]}`, read: true},
		{name: "excluded", options: `{"inbox_exclude_chats":["` + chat + `"],"owner_promise_groups":["` + chat + `"]}`},
		{name: "excluded by the manager", options: `{"owner_promise_groups":["` + chat + `"]}`, managed: []string{chat}},
		{name: "another chat excluded", options: `{"inbox_exclude_chats":["oc_other"],"owner_promise_groups":["` + chat + `"]}`, read: true},
		{name: "a direct chat", options: direct, chat: cli.Chat{ChatMode: "p2p"}, asked: true},
		{name: "no type", options: direct, asked: true},
		{name: "an unknown type", options: direct, chat: cli.Chat{ChatType: "private"}, asked: true},
		{name: "types that disagree", options: direct, chat: cli.Chat{ChatMode: "group", IsGroup: cli.ChatGroupFalse}, asked: true},
		{name: "a record that cannot be read", options: direct, chat: cli.Chat{ChatMode: "group"}, refused: errors.New("refused"), asked: true},
		{name: "a group", options: direct, chat: cli.Chat{ChatMode: "group"}, read: true, asked: true},
	} {
		for _, kind := range []string{"replay", "promises"} {
			t.Run(tc.name+" "+kind, func(t *testing.T) {
				r := &textReader{chat: tc.chat, refused: tc.refused}
				c := New(r, nil)
				if err := errors.Join(c.SetOptions(json.RawMessage(tc.options)), c.SetManagedInboxVisibility(tc.managed, false)); err != nil {
					t.Fatal(err)
				}
				if kind == "replay" {
					things, err := c.ReplayMessages(t.Context(), chat, "2030-01-01T00:00:00Z", "2030-01-01T00:30:00Z", []string{"om_example"})
					if !tc.read && (err != nil || len(things) != 0) {
						t.Fatalf("replay of a chat that may not be read: %v, %v", things, err)
					}
				} else {
					auth, now := cli.AuthStatus{LoggedIn: true, OpenID: "ou_example_user"}, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
					for range 2 { // the first round only sets the start
						if _, err := c.pollOwnerPromises(t.Context(), auth, now); err != nil {
							t.Fatal(err)
						}
						now = now.Add(time.Hour)
					}
				}
				if (r.texts > 0) != tc.read || (r.asked > 0) != tc.asked {
					t.Fatalf("%d reads of messages and %d of the chat's record", r.texts, r.asked)
				}
			})
		}
	}
}

// commentReader is a login that watches one document.
type commentReader struct {
	Reader
	page cli.CommentPage
}

func (*commentReader) AuthStatus(context.Context) (cli.AuthStatus, error) {
	return cli.AuthStatus{LoggedIn: true, OpenID: "ou_example_user"}, nil
}

func (*commentReader) InspectDocument(_ context.Context, link string) (cli.Document, error) {
	return cli.Document{URL: link, CanonicalURL: link, Token: "doc_example", Type: "docx", Title: "Example"}, nil
}

func (*commentReader) DocumentOwner(context.Context, string, string) (string, error) {
	return "ou_example_other", nil
}

func (r *commentReader) ListComments(context.Context, string, string, int) (cli.CommentPage, error) {
	return r.page, nil
}

// An edited reply is new when its own revision is, whatever another thread of the document has seen since. It is handed
// over once, under the reply's ID, and an answer that is older than what was seen changes nothing.
func TestEditedReplyIsNotHiddenByAnotherThread(t *testing.T) {
	const link = "https://example.feishu.cn/docx/doc_example"
	raw := func(minute string) json.RawMessage { return json.RawMessage(`"2030-01-02T10:` + minute + `:00Z"`) }
	comment := func(id, reply, updated, text string) cli.Comment {
		content := func(text string) json.RawMessage {
			return json.RawMessage(`{"elements":[{"type":"text_run","text":"` + text + `"},{"type":"mention","mention_user":{"open_id":"ou_example_user"}}]}`)
		}
		return cli.Comment{ID: id, UserID: "ou_example_peer", CreateTime: raw("00"), Content: content("Root"),
			ReplyList: cli.ReplyList{Replies: []cli.Reply{{ID: reply, UserID: "ou_example_peer", CreateTime: raw("01"), UpdateTime: raw(updated), Content: content(text)}}}}
	}
	r := &commentReader{}
	c := New(r, nil)
	if err := c.SetOptions(json.RawMessage(`{"documents":["` + link + `"]}`)); err != nil {
		t.Fatal(err)
	}
	poll := func(first, second cli.Comment) (bool, map[string]string) {
		t.Helper()
		r.page = cli.CommentPage{Comments: []cli.Comment{first, second}}
		moved := c.pollDocuments(t.Context())
		last := map[string]string{}
		for thread, thing := range inboxThings(t, c) {
			last[thread] = thing.Last
		}
		return moved, last
	}
	poll(comment("later", "r1", "01", "One"), comment("earlier", "r2", "01", "Two"))
	const thread = "doc:" + link + ":earlier"
	// Both replies were edited. The thread that comes first has the later edit.
	for round, want := range []bool{true, false} {
		moved, last := poll(comment("later", "r1", "09", "One again"), comment("earlier", "r2", "05", "Two again"))
		if moved != want || last[thread] != "r2@2030-01-02T10:05:00Z" || last["doc:"+link+":later"] != "r1@2030-01-02T10:09:00Z" {
			t.Fatalf("round %d after the edits: moved=%v, %v", round, moved, last)
		}
	}
	// A later edit of the thread the cursor is ahead of, and then a stale answer.
	if moved, last := poll(comment("later", "r1", "09", "One again"), comment("earlier", "r2", "07", "Two at last")); !moved || last[thread] != "r2@2030-01-02T10:07:00Z" {
		t.Fatalf("an edit behind the document's cursor: moved=%v, %v", moved, last)
	}
	if moved, last := poll(comment("later", "r1", "09", "One again"), comment("earlier", "r2", "05", "Two again")); moved || last[thread] != "r2@2030-01-02T10:07:00Z" {
		t.Fatalf("a stale answer: moved=%v, %v", moved, last)
	}
}
