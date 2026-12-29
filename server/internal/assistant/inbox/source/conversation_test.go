package source

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func chatItem(id, thread string) *record.InboxItem {
	return &record.InboxItem{ID: id, Source: "chat", Kind: "group", Last: "m-" + id, Connector: &assistantwire.InboxConnector{Thread: thread}}
}

// A conversation's items, and those merged with them, are looked at together: what they are linked to is told, unless one
// of them excludes the conversation.
func TestRelatedToLooksAtEverythingMerged(t *testing.T) {
	none := func(string) bool { return false }
	setup := func() (*Desk, *record.InboxItem, *Conversation) {
		it, member, other := chatItem("a", "room-1"), chatItem("b", "room-2"), chatItem("c", "room-3")
		it.Agent = &record.InboxAgent{MachineID: "m1", SessionID: " s1 ", TodoID: "todo-1"}
		it.MergedFrom = []assistantwire.InboxMergeRef{{ID: "b"}}
		member.MergedInto, member.Handling = "a", &assistantwire.InboxHandling{MachineID: "m2", SessionID: "s2"}
		other.Agent = &record.InboxAgent{MachineID: "m3", SessionID: "s3", TodoID: "todo-3"}
		d, _ := groupDesk(it, member, other)
		c := NewConversation("chat", "", map[string]bool{"room-1": true}, nil)
		return d, member, &c
	}
	d, member, c := setup()
	to, excluded := d.RelatedTo("", c, nil, none)
	want := []assistantwire.SessionRef{{MachineID: "m1", SessionID: "s1"}, {MachineID: "m2", SessionID: "s2"}}
	if excluded || !slices.Equal(to.Todos(), []string{"todo-1"}) || !slices.Equal(to.Sessions(), want) {
		t.Fatalf("excluded %v, to-dos %q, sessions %v", excluded, to.Todos(), to.Sessions())
	}
	if to, _ := d.RelatedTo("c", nil, nil, none); !slices.Equal(to.Todos(), []string{"todo-3"}) {
		t.Fatalf("by its id: %q", to.Todos())
	}
	direct := func(source string) bool { return source == "chat" }
	if _, excluded := d.RelatedTo("", c, nil, direct); excluded {
		t.Fatal("group chats are taken for direct ones")
	}
	member.Kind = "dm"
	if _, excluded := d.RelatedTo("", c, nil, direct); !excluded {
		t.Fatal("a direct chat merged with the item does not exclude it")
	}
	if _, excluded := d.RelatedTo("", c, nil, none); excluded {
		t.Fatal("a direct chat of a source that is not named excludes")
	}
}

func TestHasBot(t *testing.T) {
	bot := chatItem("a", "room-1")
	d, _ := groupDesk(bot, chatItem("b", "room-2"))
	room := func(id string) Conversation { return NewConversation("chat", "", map[string]bool{id: true}, nil) }
	if d.HasBot(room("room-1")) {
		t.Fatal("a group is taken for a bot")
	}
	bot.Kind = kindBot
	if !d.HasBot(room("room-1")) || d.HasBot(room("room-2")) {
		t.Fatalf("its own %v, another's %v", d.HasBot(room("room-1")), d.HasBot(room("room-2")))
	}
}

func TestAtMessage(t *testing.T) {
	d, _ := groupDesk(chatItem("a", "room-1"), chatItem("b", "room-1"), chatItem("c", "room-2"))
	if got := d.AtMessage("chat", "room-1", "m-b"); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("at its newest message: %q", got)
	}
	if got := append(d.AtMessage("other", "room-1", "m-b"), d.AtMessage("chat", "room-2", "m-b")...); len(got) != 0 {
		t.Fatalf("of another source or thread: %q", got)
	}
}
