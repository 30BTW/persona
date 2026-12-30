package orcahost

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// The rows and what the bots' list said of the Home Chats are read apart, so either may be behind the other when the node
// lists the sessions (#50238). Whatever it has of the two, in whatever order the rows come:
//  1. an open Home Chat folds under no chat, so no two chats fold under each other either;
//  2. a chat folds under a chat of its own bot alone, and one that is listed;
//  3. every automatic run and every earlier Home Chat folds under its bot's open Home Chat, when the rows have one and the
//     bot's list was read;
//  4. an open chat folds under no closed one: a new Home Chat that no list names yet is such a chat;
//  5. each row keeps the bot it is marked with, and one without a mark gets that of the folder it is in, once it is known.
func TestRapidOrcaBotChatsFoldUnderTheOpenHomeChat(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		homes := &BotHomes{keep: map[string]bool{}}
		var list []proto.Session
		botOf, openHome, read, runs := map[string]proto.BotID{}, map[proto.BotID]string{}, map[proto.BotID]bool{}, []string{}
		opened, known := map[string]bool{}, map[proto.BotID]bool{} // known: something says whose folder it is
		for b := range rapid.IntRange(1, 3).Draw(t, "bots") {
			bot, folder := proto.BotID(fmt.Sprintf("bot-%d", b)), fmt.Sprintf("/home/example/.orca/bots/b%d", b)
			name := func(i int) string { return fmt.Sprintf("home-%d-%d", b, i) }
			row := func(id, dir string, marked, home bool, status string) {
				s := proto.Session{SessionID: id, Cwd: dir, Host: proto.EngineOrca, Status: status}
				if marked {
					s.SetBot(&proto.BotRef{ID: bot, Name: "Helper", Home: home})
					known[bot] = known[bot] || home
				}
				list, botOf[id] = append(list, s), bot
			}
			had := rapid.IntRange(1, 4).Draw(t, "Home Chats so far") // the last is the open one
			for i := range had {
				open := i == had-1
				said := !open || rapid.IntRange(0, 3).Draw(t, "marked") > 0
				if !open && rapid.Bool().Draw(t, "not listed any more") {
					continue
				}
				status := string(proto.StatusOffline)
				if open {
					status, opened[name(i)] = proto.StatusIdle, true
					if said {
						openHome[bot] = name(i)
					}
				} else {
					runs = append(runs, name(i))
				}
				// The book keeps an earlier Home Chat as it last was: the row may still say it is the Home Chat.
				row(name(i), folder, true, open && said || !open && rapid.Bool().Draw(t, "stale mark"), status)
			}
			if rapid.Bool().Draw(t, "a run") {
				runs = append(runs, fmt.Sprintf("run-%d", b))
				opened[runs[len(runs)-1]] = true
				row(runs[len(runs)-1], filepath.Join(folder, "work"), rapid.Bool().Draw(t, "marked"), false, proto.StatusIdle)
			}
			if rapid.Bool().Draw(t, "a side chat") {
				homes.keep[fmt.Sprintf("side-%d", b)], opened[fmt.Sprintf("side-%d", b)] = true, true
				row(fmt.Sprintf("side-%d", b), folder, true, false, proto.StatusIdle)
			}
			if read[bot] = rapid.Bool().Draw(t, "the bots' list was read"); read[bot] {
				known[bot] = true
				said := name(rapid.IntRange(0, had-1).Draw(t, "the Home Chat it had"))
				homes.keep[said] = true
				homes.homes = append(homes.homes, orcaBotHome{folder: folder, session: said, botID: bot, botName: "Helper"})
			}
		}
		at := make([]int, len(list))
		for i := range at {
			at[i] = i
		}
		shuffled := make([]proto.Session, 0, len(list))
		for _, i := range rapid.Permutation(at).Draw(t, "rows") {
			shuffled = append(shuffled, list[i])
		}
		list = shuffled
		homes.homes = rapid.Permutation(homes.homes).Draw(t, "bots' list")
		LinkBotRuns(list, homes)
		under, listed := map[string]string{}, map[string]bool{}
		for _, s := range list {
			under[s.SessionID], listed[s.SessionID] = s.ParentAgentID(), true
			if bot := botOf[s.SessionID]; s.Bot() == nil && known[bot] || s.Bot() != nil && s.Bot().ID != bot {
				t.Fatalf("%s is marked %+v, want %s", s.SessionID, s.Bot(), botOf[s.SessionID])
			}
		}
		for bot, home := range openHome {
			if under[home] != "" {
				t.Fatalf("the open Home Chat %s of %s folds under %s", home, bot, under[home])
			}
		}
		for id, parent := range under {
			if parent != "" && (!listed[parent] || botOf[parent] != botOf[id] || under[parent] != "") {
				t.Fatalf("%s folds under %s, which folds under %q", id, parent, under[parent])
			}
			if parent != "" && opened[id] && !opened[parent] {
				t.Fatalf("%s is open and folds under %s, which is closed", id, parent)
			}
		}
		for _, id := range runs {
			if bot := botOf[id]; read[bot] && openHome[bot] != "" && under[id] != openHome[bot] {
				t.Fatalf("%s folds under %q, want %s", id, under[id], openHome[bot])
			}
		}
	})
}
