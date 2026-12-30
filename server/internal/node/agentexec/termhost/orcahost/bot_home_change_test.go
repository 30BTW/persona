package orcahost_test

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// A bot moves to a new Home Chat, which the rows have before the bots' list is read again: it is a row of its own in every
// list, and the chat it replaced folds under it, never the other way round (#50238).
func TestOrcaBotNewHomeChatNeverFoldsUnderTheOneItReplaced(t *testing.T) {
	o := newNamedBots(t)
	// The tabs and the bots' list are not due for an hour: what is read again is read because a chat was opened or closed.
	// The new chat has a turn already, so it is among the workspace's agents before the tabs have it.
	h := startRPCBridge(t, &orcart.Client{MetaPath: o.fake.MetaPath}, filepath.Join(t.TempDir(), "chats.json"),
		20*time.Millisecond, time.Hour, time.Hour, nil)
	under := func(rows []proto.Session, id string) (string, bool) {
		for _, s := range rows {
			if s.SessionID == id {
				return s.ParentAgentID(), true
			}
		}
		return "", false
	}
	waitUntil(t, "the bots' list read", func() bool { b := h.homes.Load(); return b != nil && len(h.folded()) == len(o.chats) })
	wrong := make(chan string, 1)
	h.onRows(func(rows []proto.Session) {
		if parent, _ := under(rows, helperNew); parent != "" {
			select {
			case wrong <- parent:
			default:
			}
		}
	})
	o.set(func(o *namedBots) {
		o.homes["bot-h"], o.was = helperNew, []string{helperHome}
		o.chats = append(o.chats[1:len(o.chats):len(o.chats)], namedChat{helperNew, "folder:h", "Home"})
	})
	waitUntil(t, "the earlier Home Chat under the new one",
		func() bool { parent, _ := under(h.folded(), helperHome); return parent == helperNew })
	// Written to, it is open again, and at once a chat of its own once more: the bots' list is not due for an hour.
	o.set(func(o *namedBots) {
		o.was, o.chats = nil, append(o.chats, namedChat{helperHome, "folder:h", "Release notes"})
	})
	waitUntil(t, "the earlier Home Chat, opened again, beside the new one", func() bool {
		parent, listed := under(h.folded(), helperHome)
		return listed && parent == ""
	})
	select {
	case parent := <-wrong:
		t.Errorf("a list had the new Home Chat under %s", parent)
	default:
	}
}

// Nobody named an earlier Home Chat or a chat just started: Orca's list has no title for them and Orca shows a word of its
// own, "Home" or "<Agent> Chat". Their rows say so, that an app can show what the chat is about as the bot's chat list
// does. A chat somebody gave that very name has it as its title in Orca's list, and is not marked.
func TestOrcaBotChatsThatNobodyNamedSayIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	o := newNamedBots(t)
	peer, rows, stop := namesBridge(t, o.fake, orca.OpenBook(path))
	untitled := func(what string, want map[string]bool) {
		t.Helper()
		var got map[string]orcawire.SessionRow
		waitUntil(t, what, func() bool {
			got = rows()
			for id, is := range want {
				if r, ok := got[id]; !ok || r.Bot == nil || r.Bot.Untitled != is {
					return false
				}
			}
			return true
		})
	}
	untitled("no chat without a name", map[string]bool{helperHome: false, helperSide: false, checkerHome: false})
	o.set(func(o *namedBots) {
		o.homes["bot-h"], o.was = helperNew, []string{helperHome}
		o.chats = append(o.chats[1:len(o.chats):len(o.chats)], namedChat{helperNew, "folder:h", "Home"}, namedChat{helperRun, "folder:h", ""})
		o.tabs = map[string]string{helperRun: "Claude Chat"}
	})
	untitled("the earlier Home Chat and the new chat", map[string]bool{helperHome: true, helperRun: true, helperNew: false, helperSide: false})
	titled(t, rows, map[string]string{helperHome: "Home", helperRun: "Claude Chat"})
	if err := peer.Call(t.Context(), "session.rename", map[string]string{"session_id": helperRun, "title": "Claude Chat"}, nil); err != nil {
		t.Fatal(err)
	}
	untitled("the chat named just what Orca called it", map[string]bool{helperHome: true, helperRun: false})
	settle(t, o.fake)
	untitled("the same with the list read again", map[string]bool{helperHome: true, helperRun: false})
	o.set(func(o *namedBots) { o.was, o.wasNamed = nil, map[string]string{helperHome: "Home"} }) // its owner called it that
	untitled("the earlier Home Chat named by hand", map[string]bool{helperHome: false, helperRun: false})
	o.set(func(o *namedBots) { o.was, o.wasNamed = []string{helperHome, helperNew}, nil })
	if err := peer.Call(t.Context(), "session.rename", map[string]string{"session_id": helperNew, "title": "Home"}, nil); err != nil {
		t.Fatal(err)
	}
	titled(t, rows, map[string]string{helperNew: "Home"})
	o.set(func(o *namedBots) { // replaced too: Orca takes "Home" from it whoever gave it that, the book does not
		o.homes["bot-h"] = helperRun
		o.chats = slices.DeleteFunc(o.chats, func(c namedChat) bool { return c.id == helperNew })
	})
	untitled("one its owner had called Home while it was the Home Chat", map[string]bool{helperHome: true, helperNew: false})
	stop()
	o.fake.Stop()
	_, rows, _ = namesBridge(t, o.fake, orca.OpenBook(path))
	untitled("the same while Orca is away", map[string]bool{helperRun: false, helperSide: false})
}

// apart has fn see the rows of bot-h's chats in every list from now on.
func apart(h *rpcBridge, fn func(proto.Session)) {
	h.onRows(func(rows []proto.Session) {
		for _, s := range rows {
			if s.Bot() != nil && s.Bot().ID == "bot-h" {
				fn(s)
			}
		}
	})
}

// The first list that has a chat just started in Orca, or a Home Chat that was replaced, says that nobody named it, and has
// the new chat beside the Home Chat and not under it as a run (#50482). A chat its owner gave Orca's own word has it as a
// name from the first list on, too. The bots are not due to be read for an hour: only the chats that moved are asked for.
func TestOrcaBotChatIsRightInItsFirstList(t *testing.T) {
	o := newNamedBots(t)
	h := startRPCBridge(t, &orcart.Client{MetaPath: o.fake.MetaPath}, filepath.Join(t.TempDir(), "chats.json"),
		20*time.Millisecond, 20*time.Millisecond, time.Hour, nil)
	waitUntil(t, "the bots' list read", func() bool { b := h.homes.Load(); return b != nil && len(h.folded()) == len(o.chats) })
	const started, named = "orca_started", "orca_named"
	var mu sync.Mutex
	wrong, seen := map[string]bool{}, map[string]bool{}
	apart(h, func(s proto.Session) {
		mu.Lock()
		defer mu.Unlock()
		word := !s.Bot().Home && (s.Title == "Home" || s.Title == "Claude Chat")
		if seen[s.SessionID] = true; word && s.Bot().Untitled == (s.SessionID == named) || s.SessionID != helperHome && s.ParentAgentID() != "" {
			wrong[fmt.Sprintf("%s: %q %+v under %q", s.SessionID, s.Title, *s.Bot(), s.ParentAgentID())] = true
		}
	})
	has := func(id string) func() bool { return func() bool { mu.Lock(); defer mu.Unlock(); return seen[id] } }
	o.set(func(o *namedBots) {
		o.tabs = map[string]string{started: "Claude Chat"}
		o.chats = append(o.chats, namedChat{started, "folder:h", ""})
	})
	waitUntil(t, "the chat started in Orca", has(started))
	o.set(func(o *namedBots) { o.chats = append(o.chats, namedChat{named, "folder:h", "Claude Chat"}) })
	waitUntil(t, "the chat its owner named so", has(named))
	o.set(func(o *namedBots) {
		o.homes["bot-h"], o.was = helperNew, []string{helperHome}
		o.chats = append(o.chats[1:len(o.chats):len(o.chats)], namedChat{helperNew, "folder:h", "Home"})
	})
	waitUntil(t, "the replaced Home Chat", func() bool {
		r, ok := h.row(helperHome)
		return ok && has(helperNew)() && r.Bot != nil && !r.Bot.Home && r.Bot.Untitled
	})
	mu.Lock()
	defer mu.Unlock()
	if len(wrong) != 0 {
		t.Errorf("lists had %q", slices.Sorted(maps.Keys(wrong)))
	}
}

// A read of all bots that began before a bot got another Home Chat, and ends after it, changes nothing back: not which chat
// is the Home Chat, nor that nobody named the one it replaced.
func TestOrcaBotsReadFromBeforeAChangeIsDropped(t *testing.T) {
	o := newNamedBots(t)
	h := startRPCBridge(t, &orcart.Client{MetaPath: o.fake.MetaPath}, filepath.Join(t.TempDir(), "chats.json"),
		20*time.Millisecond, 20*time.Millisecond, 30*time.Millisecond, nil)
	waitUntil(t, "the bots' list read", func() bool { b := h.homes.Load(); return b != nil && len(h.folded()) == len(o.chats) })
	reading, end := make(chan struct{}, 1), make(chan struct{})
	o.set(func(o *namedBots) {
		o.items = func() {
			select {
			case reading <- struct{}{}:
			default:
			}
			<-end
		}
	})
	<-reading // bot-h's chats are read by now, bot-c's items are not
	o.set(func(o *namedBots) {
		o.homes["bot-h"], o.was = helperNew, []string{helperHome}
		o.chats = append(o.chats[1:len(o.chats):len(o.chats)], namedChat{helperNew, "folder:h", "Home"})
	})
	right := func() bool {
		was, listed := h.row(helperHome)
		now, too := h.row(helperNew)
		return listed && too && was.Bot != nil && !was.Bot.Home && was.Bot.Untitled && now.Bot != nil && now.Bot.Home && now.Title == helperName
	}
	waitUntil(t, "the new Home Chat while the read goes on", right)
	var back atomic.Bool
	apart(h, func(s proto.Session) {
		if s.SessionID == helperHome && (s.Bot().Home || !s.Bot().Untitled) || s.SessionID == helperNew && !s.Bot().Home {
			back.Store(true)
		}
	})
	close(end)
	settle(t, o.fake)
	if back.Load() || !right() {
		t.Error("the read from before the change undid it")
	}
}
