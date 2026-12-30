package orcahost

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
)

// BenchmarkTellBots is what the bridge does for the bots at every refresh, 1.5 seconds apart, while nothing changes:
// eight bots among sixty chats. Before #41188 it did nothing for them there.
func BenchmarkTellBots(b *testing.B) {
	told := 0
	bridge := NewBridge(nil, nil, changedLocal{told: &told}, b.Logf)
	meta := &botChatMeta{homes: map[string]bool{}}
	var chats []orcaChat
	orcaOf := map[string]string{}
	for i := range 60 {
		c := orcaChat{orca: fmt.Sprintf("orca-%d", i), agent: "claude", rev: 100,
			tree: orcart.Worktree{WorktreeID: fmt.Sprintf("folder:ws-%d", i%20), Path: fmt.Sprintf("/home/example/work/%d", i%20)},
			row:  &orcart.AgentRow{AgentType: "claude", State: "done", LastAssistantMessage: "All good.", UpdatedAt: 100, StateStartedAt: 90}}
		chats, orcaOf["persona-"+c.orca] = append(chats, c), c.orca
		if i < 8 {
			meta.homes[c.orca] = true
		}
	}
	bridge.bots.setMeta(meta, 0)
	b.ReportAllocs()
	for b.Loop() {
		bridge.tellBots(chats, orcaOf)
	}
	if told != 1 {
		b.Fatalf("told %d times, want once", told)
	}
}

// BenchmarkBotRoster reads six bots, of which one waits on its owner, from a fake Orca. "per bot" asks for each bot's
// chats and items, as every read did before #41188 and one of an Orca without bots.list still does.
func BenchmarkBotRoster(b *testing.B) {
	for _, kind := range []string{"per bot", "lists"} {
		b.Run(kind, func(b *testing.B) {
			m := newModelOrca(b)
			m.older = kind == "per bot"
			for i := range 6 {
				bot := &modelBot{id: fmt.Sprintf("b%d", i), agent: "claude",
					home: &modelChat{id: fmt.Sprintf("home-%d", i), agent: "claude", state: "done", listed: true, since: 50, moved: 60, said: []string{"Done."}}}
				if i == 0 {
					bot.items = []modelItem{{uid: "i0", status: "needs_you", question: "Merge it?"}}
				}
				m.bots = append(m.bots, bot)
			}
			c, r := &orcart.Client{MetaPath: m.MetaPath}, new(BotRoster)
			if _, err := r.Read(b.Context(), c, nil, nil); err != nil { // the first read counts every bot's items
				b.Fatal(err)
			}
			m.Reset()
			reads := 0
			for b.Loop() {
				if roster, err := r.Read(b.Context(), c, nil, nil); err != nil || len(roster.Bots) != 6 {
					b.Fatal(roster, err)
				}
				reads++
			}
			b.ReportMetric(float64(len(m.Trace("bots.roster", "bots.list", "bots.chats", "bots.items.list", "worktree.ps")))/float64(reads), "calls/op")
		})
	}
}
