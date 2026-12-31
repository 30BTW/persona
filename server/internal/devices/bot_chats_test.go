package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func blockedNow(d *Devices, machine string) string {
	return fmt.Sprint(slices.Sorted(slices.Values(d.BlockedBotChats(machine))))
}

func (s *memStore) has(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.kv[key])
}

// Whose chats a computer has listed is known to the next manager, which gets no list with them while their bot is blocked. It goes by the
// rules of now: one that only hides blocks none, and a lift brings them back.
func TestABotsChatsAreKnownAfterARestart(t *testing.T) {
	st := newMemStore()
	d := newTestDevices(t)
	d.opts.Store = st
	m := offlineMachine(d, "mac", "Studio Mac")
	m.takeRows(botNode().sessions())
	eventually(t, 5*time.Second, "the chats are kept", func() bool { return st.has(botChatsKey("mac")) != "" })
	kept := st.has(botChatsKey("mac"))
	m.takeRows(botNode().sessions()) // the same again is not written again
	block(t, m, "/bots/helper")

	next := newTestDevices(t)
	next.opts.Store = st
	m2, other := offlineMachine(next, "mac", "Studio Mac"), offlineMachine(next, "win", "Office PC")
	if got := blockedNow(next, "mac"); got != "[home side]" {
		t.Errorf("after a restart: %s", got)
	}
	if bot, blocked := next.BlockedBotChat("mac", "side", ""); !blocked || bot.ID != "b1" || !botBlocked(m2.refuseBlockedBot(t.Context(), "session.items", map[string]string{"session_id": "home"})) {
		t.Errorf("a call about one is not refused: %+v, %t", bot, blocked)
	}
	block(t, other, "/bots/helper")
	if got := blockedNow(next, "win"); got != "[]" {
		t.Errorf("another computer with the same rule: %s", got)
	}
	block(t, m2, "/work/site")
	if got := blockedNow(next, "mac"); got != "[side]" {
		t.Errorf("the folder of its side chat alone: %s", got)
	}
	block(t, m2, "") // the rule that hides stays
	if got := blockedNow(next, "mac"); got != "[]" {
		t.Errorf("lifted: %s", got)
	}
	if now := st.has(botChatsKey("mac")); now != kept {
		t.Errorf("written without anything new: %s", now)
	}
}

// Of the sessions something is kept of from before that, the computer is asked, once on a connection and while a folder is blocked. Only its
// word about one that it was asked of counts, for the next manager too.
func TestTheComputerSaysWhoseChatsOldSessionsAre(t *testing.T) {
	st := newHeldMem()
	putHeld(t, st, "maybe", "a", db.HeldFailed, db.HeldUnclear, time.Now())
	d, _ := heldDevices(t, st, time.Hour)
	var told []string
	var mu sync.Mutex
	d.opts.HiddenAgentDirsChanged = func(machine string) { mu.Lock(); defer mu.Unlock(); told = append(told, machine) }
	n, up := botNode(), make(chan struct{})
	n.listed = []string{"second"}
	close(up)
	var asked [][]wireids.SessionID
	failing := true
	n.whose = func(sessions []wireids.SessionID) (proto.SessionsBots, error) {
		mu.Lock()
		defer mu.Unlock()
		slices.Sort(sessions)
		if asked = append(asked, sessions); failing {
			return proto.SessionsBots{}, errors.New("busy")
		}
		chat := func(id wireids.SessionID, bot proto.BotID) proto.SessionOfBot {
			return proto.SessionOfBot{SessionID: id, Bot: proto.BotRef{ID: bot, Name: "Helper"}, Folder: "/work/site", Home: "/bots/helper"}
		}
		return proto.SessionsBots{Chats: []proto.SessionOfBot{chat("archived", "b1"), chat("maybe", "b1"), chat("not-asked", "b1"), chat("plain", "")}}, nil
	}
	m := laterMachine(t, d, "mac", "Studio Mac", n, up)
	eventually(t, 5*time.Second, "the list", func() bool { return len(m.sessionList()) == 1 })
	times := func() int { mu.Lock(); defer mu.Unlock(); return len(asked) }
	learn := func() {
		d.LearnBotChats("mac", func() []string { return []string{"archived", "plain", "second", "archived"} })
	}
	learn()
	m.botChats.mu.Lock()
	early := m.botChats.asked
	m.botChats.mu.Unlock()
	if d.LearnBotChats("nope", nil); early != nil {
		t.Fatal("asked while nothing is blocked")
	}
	block(t, m, "/bots/helper")
	learn()
	eventually(t, 5*time.Second, "the question", func() bool { return times() == 1 })
	eventually(t, 5*time.Second, "that it was not answered", func() bool {
		m.botChats.mu.Lock()
		defer m.botChats.mu.Unlock()
		return m.botChats.asked == nil
	})
	learn() // not at once
	mu.Lock()
	failing = false
	mu.Unlock()
	m.botChats.mu.Lock()
	m.botChats.askAgain = time.Time{}
	m.botChats.mu.Unlock()
	learn()
	eventually(t, 5*time.Second, "the answer", func() bool { return blockedNow(d, "mac") == "[archived maybe]" })
	learn()
	if want := []wireids.SessionID{"archived", "maybe", "plain"}; times() != 2 || !slices.Equal(asked[1], want) {
		t.Errorf("asked %v, want %v twice", asked, want)
	}
	eventually(t, 5*time.Second, "the rows told anew", func() bool { mu.Lock(); defer mu.Unlock(); return len(told) == 2 }) // the rule, and this
	eventually(t, 5*time.Second, "that it is kept", func() bool {
		var book botChatBook
		found, err := st.Setting(t.Context(), botChatsKey("mac"), &book)
		return found && err == nil && book.Chats["maybe"].Bot.ID == "b1" && book.Homes["b1"] == "/bots/helper"
	})
	next := newTestDevices(t)
	next.opts.Store = st
	offlineMachine(next, "mac", "Studio Mac")
	if got := blockedNow(next, "mac"); got != "[archived maybe]" {
		t.Errorf("after a restart, away: %s", got)
	}
}

// A computer is asked once on each connection, and once more a while after it did not answer.
func TestWhenTheComputerIsAskedWhoseChats(t *testing.T) {
	var c botChats
	first, second, now := new(rpc.Peer), new(rpc.Peer), time.Now()
	want := func(what string, peer *rpc.Peer, at time.Duration, asks bool) {
		t.Helper()
		if got := c.asks(peer, now.Add(at)); got != asks {
			t.Errorf("%s: %t", what, got)
		}
	}
	want("before the book is read", first, 0, false)
	c.read = true
	want("away", nil, 0, false)
	want("here", first, 0, true)
	want("the same connection", first, time.Hour, false)
	want("back", second, 0, true)
	c.unanswered(now)
	want("no answer, at once", second, botChatsAgain-time.Second, false)
	want("no answer, later", second, botChatsAgain, true)
	want("and once", second, 2*botChatsAgain, false)
}

// unreadStore is a store that can be written while it cannot be read.
type unreadStore struct {
	*memStore
	unread atomic.Bool
}

func (s *unreadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.unread.Load() {
		return false, errors.New("not read")
	}
	return s.memStore.Setting(ctx, key, out)
}

// What cannot be read is not written over, and is read again later. What the lists say meanwhile holds, and is added to it.
func TestABookThatCannotBeRead(t *testing.T) {
	st := &unreadStore{memStore: newMemStore()}
	book, _ := json.Marshal(botChatBook{Chats: map[string]botChat{"old": {Bot: proto.BotRef{ID: "b1"}, Folder: "/bots/helper"}, "side": {Bot: proto.BotRef{ID: "b1"}, Folder: "/before"}}})
	rules, _ := json.Marshal([]proto.HiddenAgentDir{{Pattern: "/bots/helper", Enabled: true, Action: proto.AgentDirBlock}})
	st.kv = map[string]json.RawMessage{botChatsKey("mac"): book, hiddenAgentDirsKey("mac"): rules}
	d := newTestDevices(t)
	d.opts.Store = st
	m := offlineMachine(d, "mac", "Studio Mac")
	if !d.BlocksAgentFolder("mac", "/bots/helper") {
		t.Fatal("the rule is read")
	}
	st.unread.Store(true)
	m.takeRows(botNode().sessions())
	if got := blockedNow(d, "mac"); got != "[home side]" {
		t.Errorf("by the lists alone: %s", got)
	}
	eventually(t, 5*time.Second, "the write to end", func() bool { m.botChats.mu.Lock(); defer m.botChats.mu.Unlock(); return !m.botChats.writing })
	st.unread.Store(false)
	if st.has(botChatsKey("mac")) != string(book) {
		t.Fatal("written over")
	}
	m.botChats.mu.Lock()
	m.botChats.readAgain = time.Time{}
	m.botChats.mu.Unlock()
	m.takeRows(botNode().sessions())
	eventually(t, 5*time.Second, "both kept", func() bool {
		var now botChatBook
		_, err := st.Setting(t.Context(), botChatsKey("mac"), &now)
		return err == nil && len(now.Chats) == 4 && now.Chats["side"].Folder == "/work/site"
	})
	if got := blockedNow(d, "mac"); got != "[home old side]" {
		t.Errorf("with what was kept: %s", got)
	}
}

// The book is bounded: the chat unseen for the longest goes first.
func TestTheBookOfABotsChatsIsBounded(t *testing.T) {
	var c botChats
	now := time.Now()
	for i := range botChatsKept + 2 {
		c.put(fmt.Sprint(i), botChat{Bot: proto.BotRef{ID: "b1"}, Folder: "/bots/helper", Seen: now.Add(time.Duration(i) * time.Second)}, "")
	}
	if len(c.book.Chats) != botChatsKept || c.folders("0") != nil || c.folders("1") != nil || c.folders("2") == nil {
		t.Errorf("%d kept, the oldest %v %v %v", len(c.book.Chats), c.folders("0"), c.folders("1"), c.folders("2"))
	}
}

// The same chat listed again is nothing to write down, but that it was seen after a long while is.
func TestWhatIsNewInTheBookOfABotsChats(t *testing.T) {
	var c botChats
	now := time.Now()
	put := func(what string, chat botChat, home string, changed bool) {
		t.Helper()
		c.changed = false
		if c.put("chat", chat, home); c.changed != changed {
			t.Errorf("%s: changed %t", what, c.changed)
		}
	}
	chat := botChat{Bot: proto.BotRef{ID: "b1", Name: "Helper"}, Folder: "/bots/helper", Seen: now}
	put("a new chat", chat, "", true)
	put("the same", chat, "", false)
	put("where its bot lives", chat, "/bots/helper", true)
	chat.Seen = now.Add(botChatSeenEvery - time.Second)
	put("seen again", chat, "/bots/helper", false)
	chat.Seen = now.Add(botChatSeenEvery)
	put("seen after a week", chat, "/bots/helper", true)
	chat.Folder = "/work/site"
	put("moved", chat, "", true)
	chat.Folder = ""
	put("its folder not known now", chat, "", false)
	if got := c.folders("chat"); !slices.Equal(got, []string{"/work/site", "/bots/helper"}) {
		t.Errorf("its folders are %v", got)
	}
}
