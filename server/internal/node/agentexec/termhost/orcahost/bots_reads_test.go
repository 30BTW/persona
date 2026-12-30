package orcahost

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// readsBot is one of the bots of these tests: its folder is its id, and version is what Orca knows of it now, which every
// one of its names says.
func readsBot(id string, version int) (*proto.OrcaBot, []proto.OrcaRef, map[proto.OrcaRef]string, []proto.OrcaRef) {
	home := proto.OrcaRef("home-" + id)
	return &proto.OrcaBot{BotID: proto.OrcaRef(id), Name: id, HomeSessionID: home, HomeTitle: fmt.Sprint(version)}, []proto.OrcaRef{home},
		map[proto.OrcaRef]string{home: fmt.Sprint(version)}, []proto.OrcaRef{proto.OrcaRef(fmt.Sprintf("closed-%s-%d", id, version))}
}

// readsVersion is the version of id's that m has, 0 for none, and -1 when what it has is of two versions.
func readsVersion(m *botChatMeta, id string) (version int) {
	fmt.Sscan(m.titles["home-"+id], &version)
	for chat, owner := range m.untitled {
		if owner == proto.OrcaRef(id) && chat != "started-"+id && chat != fmt.Sprintf("closed-%s-%d", id, version) {
			return -1
		}
	}
	return version
}

// A read of all bots, and one of the bots whose chats moved, ask Orca at one time and tell what they learned at another, with
// the other's in between, and a bot's chat is named or started from here meanwhile (#50569). Whatever the order:
//  1. what is known of a bot never goes back to something older;
//  2. it is of one moment, not some of it from another;
//  3. a read that ends with nothing else learned since it began is taken.
func TestRapidReadsOfTheBotsNeverUndoEachOther(t *testing.T) {
	ids := []string{"a", "b", "c"}
	rapid.Check(t, func(t *rapid.T) {
		var st orcaBotsState
		now := map[string]int{"a": 1, "b": 1, "c": 1} // Orca's
		type read struct {
			known *botChatMeta
			edits int
			meta  *botChatMeta
			moved map[proto.OrcaRef]bool // nil: all bots
			left  []string               // the bots still to be asked for
			clean bool                   // nothing was learned since it began
		}
		reads := map[string]*read{} // "all" and "moved": there is one of each at a time
		first := newBotChatMeta()
		for _, id := range ids {
			bot, open, titles, untitled := readsBot(id, now[id])
			first.take(bot, id, open, titles, untitled)
		}
		st.setMeta(first, 0)
		// pick is one of the reads that ask some bot next, or that have asked them all.
		pick := func(t *rapid.T, asks bool) (string, *read) {
			var kinds []string
			for _, kind := range []string{"all", "moved"} {
				if r := reads[kind]; r != nil && asks == (len(r.left) > 0) {
					kinds = append(kinds, kind)
				}
			}
			if len(kinds) == 0 {
				t.Skip("none")
			}
			kind := rapid.SampledFrom(kinds).Draw(t, "read")
			return kind, reads[kind]
		}
		begin := func(kind string, of []string) {
			r := &read{meta: newBotChatMeta(), left: of, clean: true}
			if r.known, r.edits = st.botMetaSince(); kind == "moved" {
				r.moved = map[proto.OrcaRef]bool{}
				for _, id := range of {
					r.moved[proto.OrcaRef(id)] = true
				}
			}
			reads[kind] = r
		}
		learned := func(by string) {
			for kind, r := range reads {
				r.clean = r.clean && kind == by
			}
		}
		check := func(what string, before *botChatMeta) {
			for _, id := range ids {
				if got, was := readsVersion(st.botMeta(), id), readsVersion(before, id); got < was {
					t.Fatalf("%s: bot %s is known as of %d, and was as of %d", what, id, got, was)
				}
			}
		}
		t.Repeat(map[string]func(*rapid.T){
			"Orca changes": func(t *rapid.T) { now[rapid.SampledFrom(ids).Draw(t, "bot")]++ },
			"a read of all begins": func(t *rapid.T) {
				if reads["all"] != nil {
					t.Skip("one at a time")
				}
				begin("all", rapid.Permutation(ids).Draw(t, "order"))
			},
			"a read of some begins": func(t *rapid.T) {
				if reads["moved"] != nil {
					t.Skip("one at a time")
				}
				begin("moved", rapid.Permutation(ids).Draw(t, "moved")[:rapid.IntRange(1, 2).Draw(t, "many")])
			},
			"one asks for a bot": func(t *rapid.T) {
				_, r := pick(t, true)
				bot, open, titles, untitled := readsBot(r.left[0], now[r.left[0]])
				r.meta.take(bot, r.left[0], open, titles, untitled)
				r.left = r.left[1:]
			},
			"one ends": func(t *rapid.T) {
				kind, r := pick(t, false)
				before, taken, changed := st.botMeta(), false, true
				if kind == "all" {
					var stale bool
					changed, stale = st.setMeta(r.meta, r.edits)
					taken = !stale
				} else {
					r.meta.copyOf(r.known, func(owner proto.OrcaRef) bool { return !r.moved[owner] })
					taken = st.amend(r.meta, r.edits, nil)
				}
				if delete(reads, kind); r.clean && !taken {
					t.Fatalf("the read %q was dropped, with nothing learned since it began", kind)
				}
				if check("the read "+kind+" ended", before); taken && changed {
					learned(kind)
				}
			},
			"a chat is started from here": func(t *rapid.T) {
				id := rapid.SampledFrom(ids).Draw(t, "bot")
				before := st.botMeta()
				st.noteStarted(proto.OrcaRef(id), "started-"+id)
				learned("")
				check("a chat started from here", before)
			},
			"": func(t *rapid.T) {
				m := st.botMeta()
				for _, id := range ids {
					if readsVersion(m, id) < 0 {
						t.Fatalf("bot %s is known as of two moments: %+v", id, m.untitled)
					}
				}
			},
		})
	})
}

// A refresh reads the chats of the bot whose chat moved while a read of all bots, which knows something new of another bot,
// ends: both are known after it, in the same refresh (#50569).
func TestRecheckBotsKeepsWhatAReadOfAllLearnedMeanwhile(t *testing.T) {
	f := orcarttest.New(t)
	b := NewBridge(&orcart.Client{MetaPath: f.MetaPath}, nil, startLocal{}, t.Logf)
	at := func(a, other int) *botChatMeta {
		m := newBotChatMeta()
		for id, version := range map[string]int{"/a": a, "/b": other} {
			bot, open, titles, untitled := readsBot(id, version)
			m.take(bot, id, open, titles, untitled)
		}
		return m
	}
	b.bots.setMeta(at(1, 1), 0)
	var once sync.Once
	asked := 0
	f.Handle("bots.chats", func(orcarttest.Params) any {
		asked++
		once.Do(func() { // the read of all bots began before this one
			_, edits := b.bots.botMetaSince()
			if _, stale := b.bots.setMeta(at(1, 2), edits); stale {
				t.Error("the read of all bots was dropped")
			}
		})
		return orcarttest.Params{"bot": "/a", "chats": []any{orcarttest.Params{"id": "home-/a", "title": "2", "home": true, "lastActivityAt": 1},
			orcarttest.Params{"id": "closed-/a-2", "title": nil, "closed": true, "lastActivityAt": 1}}}
	})
	b.recheckBots(context.Background(), []orcaChat{{orca: "home-/a", tree: orcart.Worktree{WorktreeID: "folder:a", Path: filepath.FromSlash("/a")}}})
	got := b.bots.botMeta()
	if a, other := readsVersion(got, "/a"), readsVersion(got, "/b"); a != 2 || other != 2 {
		t.Errorf("after it bot a is known as of %d and bot b as of %d, want 2 and 2", a, other)
	}
	if asked != 2 {
		t.Errorf("Orca was asked %d times, want once more after the other read ended", asked)
	}
}
