package orcahost_test

import (
	"path/filepath"
	"slices"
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
