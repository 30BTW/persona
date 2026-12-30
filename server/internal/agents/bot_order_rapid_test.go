package agents

// Property tests for the order of the bots (bot_row.go, #50238), in the whole list and in its pages. Stated apart from the
// code, as what an owner may count on: the ones that wait on them come first, pinned ones first among these and among the
// others, then the newest; the same bots are in the same order whichever way they were found and however the list is
// read; and the filter for those that wait holds as many as its count says and as the rows show.

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"pgregory.net/rapid"
)

func TestRapidBotsKeepTheirOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 9).Draw(t, "bots")
		bots := map[string]proto.OrcaBot{}
		var ids, pins []string
		for i := range n {
			id := fmt.Sprintf("bot-%d", i)
			bots[id] = proto.OrcaBot{BotID: proto.OrcaRef(id), Name: "Helper", HomeSessionID: "chat", LastActiveMs: rapid.Int64Range(1, 3).Draw(t, "last active"),
				NeedsYou: rapid.IntRange(0, 1).Draw(t, "waits"), State: rapid.SampledFrom([]proto.OrcaBotState{proto.OrcaBotStateIdle, proto.OrcaBotStateBlocked}).Draw(t, "state")}
			ids = append(ids, id)
			if rapid.Bool().Draw(t, "pinned") {
				pins = append(pins, "bot_"+DiscoveredBot("studio", id, "").ID+":"+BotSessionKey)
			}
		}
		// serve is a manager that found the bots in some order, beside an extension's agents.
		serve := func() *Service {
			registry := NewBotRegistry(nil, nil)
			registry.UseLookup(func(_, id string) (BotRow, bool) { return RowOfBot("studio", "Studio", bots[id], true), true })
			svc := NewService(nil, nil, nil)
			gateway := &memSource{name: "gateway", sessions: []AgentSession{AgentSession{SessionKey: "a", Provider: "grok_bot", RankTimeMs: 1},
				AgentSession{SessionKey: "b", Provider: "grok_bot", RankTimeMs: 3, UnreadCount: 1}}}
			found := rapid.Permutation(ids).Draw(t, "found in")
			at := rapid.IntRange(0, len(found)).Draw(t, "the extension after")
			for i := 0; i <= len(found); i++ {
				if i == at {
					svc.Add(gateway)
				}
				if i < len(found) {
					src, err := registry.Source(DiscoveredBot("studio", found[i], "Helper"))
					if err != nil {
						t.Fatal(err)
					}
					svc.Add(src)
				}
			}
			if _, err := svc.PutPrefs(t.Context(), Prefs{Pins: pins}); err != nil {
				t.Fatal(err)
			}
			return svc
		}
		botsOf := func(list []Session) (rows []Session) {
			for _, s := range list {
				if s.Bot != nil {
					rows = append(rows, s)
				}
			}
			return rows
		}
		names := func(list []Session) (ids []string) {
			for _, s := range list {
				ids = append(ids, s.ID)
			}
			return ids
		}
		svc := serve()
		all, err := svc.Sessions(t.Context(), "", "")
		if err != nil || len(all) != n+2 {
			t.Fatalf("%d rows: %v", len(all), err)
		}
		rows := botsOf(all)
		waits := func(s Session) bool { return s.Bot.Status == proto.BotNeedsYou }
		pinned := func(s Session) bool { return slices.Contains(pins, s.ID) }
		waiting := 0
		for i, s := range rows {
			if waits(s) {
				waiting++
			}
			if i == 0 {
				continue
			}
			prev := rows[i-1]
			switch {
			case waits(prev) != waits(s):
				if waits(s) {
					t.Fatalf("%s waits on the user, after %s, which does not", s.ID, prev.ID)
				}
			case pinned(prev) != pinned(s):
				if pinned(s) {
					t.Fatalf("%s is pinned, after %s, which is not", s.ID, prev.ID)
				}
			case prev.RankTimeMs < s.RankTimeMs, prev.RankTimeMs == s.RankTimeMs && prev.ID >= s.ID:
				t.Fatalf("%s (%d) stands before %s (%d)", prev.ID, prev.RankTimeMs, s.ID, s.RankTimeMs)
			}
		}
		again, err := serve().Sessions(t.Context(), "", "")
		if err != nil || !slices.Equal(names(botsOf(again)), names(rows)) {
			t.Fatalf("found in another order: %v, want %v (%v)", names(botsOf(again)), names(rows), err)
		}
		page := func(o sessionlist.Options) (ids []string, total int) {
			o.Limit = rapid.IntRange(1, 4).Draw(t, "page")
			for {
				p, err := svc.ListPage(t.Context(), o)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range p.Sessions {
					raw, _ := json.Marshal(v)
					var row Session
					_ = json.Unmarshal(raw, &row)
					ids = append(ids, row.ID)
				}
				if total = p.Total; !p.HasMore {
					return ids, total
				}
				o.Cursor = p.NextCursor
			}
		}
		if got, total := page(sessionlist.Options{Providers: []string{"bot"}, Summary: true}); !slices.Equal(got, names(rows)) || total != n {
			t.Fatalf("the pages join to %v (%d), want %v", got, total, names(rows))
		}
		got, total := page(sessionlist.Options{Provider: "bot", State: "needs_you"})
		counts, err := svc.ListCounts(t.Context(), sessionlist.Options{Provider: "bot"})
		if err != nil || !slices.Equal(got, names(rows[:waiting])) || total != waiting || counts.State["needs_you"] != waiting || counts.State["unread"] != 0 {
			t.Fatalf("those that wait: %v (%d), counted %v, want %v (%v)", got, total, counts.State, names(rows[:waiting]), err)
		}
		// Every other view keeps to the time.
		mixed, err := svc.ListPage(t.Context(), sessionlist.Options{Limit: 200})
		if err != nil || len(mixed.Sessions) != n+2 {
			t.Fatal(err)
		}
		last := int64(1 << 62)
		for _, v := range mixed.Sessions {
			raw, _ := json.Marshal(v)
			var row Session
			_ = json.Unmarshal(raw, &row)
			if row.RankTimeMs > last {
				t.Fatalf("the list of all agents is out of time order at %s", row.ID)
			}
			last = row.RankTimeMs
		}
	})
}
