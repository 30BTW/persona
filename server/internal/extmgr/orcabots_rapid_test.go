package extmgr

// Property tests for the rows of Agents → Bots (orcabots_rows.go), driven through the manager's own reads and lists:
//   - a computer's last answer has one row for each of its bots, whatever order it lists them in;
//   - a bot is unavailable exactly while the last look did not find it there, or it has no chat open;
//   - an app that pulls again only what it is told of shows what the rows say, whatever happens to the bots and their
//     computer, and is told of nothing that did not change;
//   - a computer is read once at a time, and what is said of it during a read is read after it.

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// changeOrcaBot draws a change of the computer's bots: another one, one fewer, or another value of one of a bot's facts,
// among them values that differ in Orca and read the same in a row.
func changeOrcaBot(rt *rapid.T, bots []proto.OrcaBot) []proto.OrcaBot {
	pick := rapid.IntRange(1, 4).Draw(rt, "bot")
	id := proto.OrcaRef(fmt.Sprintf("bot-%d", pick))
	at := slices.IndexFunc(bots, func(b proto.OrcaBot) bool { return b.BotID == id })
	if at < 0 {
		return append(bots, proto.OrcaBot{BotID: id, Name: "Bot " + string(id), Agent: "claude", HomeSessionID: "chat-" + id,
			Folder: "/home/example/.orca/bots/" + string(id), LastActiveMs: 1000})
	}
	b := &bots[at]
	switch rapid.SampledFrom([]string{"gone", "name", "state", "paused", "items", "said", "time", "home", "chat title", "folder"}).Draw(rt, "fact") {
	case "gone":
		return slices.Delete(bots, at, at+1)
	case "name":
		b.Name = rapid.SampledFrom([]string{"Helper", "Nightly"}).Draw(rt, "name")
	case "state":
		b.State = rapid.SampledFrom([]proto.OrcaBotState{
			proto.OrcaBotStateUnknown, proto.OrcaBotStateIdle, proto.OrcaBotStateWorking, proto.OrcaBotStateBlocked,
		}).Draw(rt, "state")
	case "paused":
		b.Paused = !b.Paused
	case "items":
		b.NeedsYou, b.Open = rapid.IntRange(0, 2).Draw(rt, "waiting"), rapid.IntRange(2, 3).Draw(rt, "open")
		b.Ask = rapid.SampledFrom([]string{"", "Merge it?", "Merge *it*?"}).Draw(rt, "ask")
	case "said":
		b.LastSaid = rapid.SampledFrom([]string{"", "NO_REPLY", "Done.", "**Done.**", "Looking."}).Draw(rt, "said")
	case "time":
		b.LastActiveMs += int64(rapid.IntRange(0, 1).Draw(rt, "later"))
	case "home":
		b.HomeSessionID = rapid.SampledFrom([]proto.OrcaRef{"", "chat-new"}).Draw(rt, "home")
	case "chat title":
		b.HomeTitle += "."
	case "folder":
		b.Folder += "/x"
	}
	return bots
}

func TestRapidOrcaBotRowsReachTheApps(t *testing.T) {
	h, peer := orcaBotsManager(t, true)
	h.cfg.Bots.Endpoints = []agents.BotRegistration{{ID: "mine", Provider: "orca", Title: "Mine", MachineID: "machine-b", BotID: "bot-1"}}
	h.initAgents()
	ctx, m, hub := t.Context(), h.machineByID("machine-b"), hubOf(h)
	told := func() []map[string]any { // what the apps were told since the last call
		hub.mu.Lock()
		defer hub.mu.Unlock()
		events := slices.DeleteFunc(hub.broadcasts, func(e map[string]any) bool { return e["type"] != "agents" })
		hub.broadcasts = nil
		return events
	}
	row := func(rt *rapid.T, s agents.Session, err error) string {
		if err != nil {
			rt.Fatal(err)
		}
		return string(mustJSON(s))
	}
	said := func(rt *rapid.T) map[string]string { // the rows as they are now, past every cache
		rows := map[string]string{}
		for _, st := range h.agents.Statuses(ctx) {
			list, err := h.agents.Get(st.Source).Sessions(ctx)
			if err != nil {
				rt.Fatal(err)
			}
			for _, s := range list {
				rows[s.ID] = row(rt, s, nil)
			}
		}
		return rows
	}
	pull := func(rt *rapid.T) map[string]string { // the app's whole list
		list, err := h.agents.Sessions(ctx, "", "")
		if err != nil {
			rt.Fatal(err)
		}
		rows := map[string]string{}
		for _, s := range list {
			if rows[s.ID] != "" {
				rt.Fatalf("two rows of %s", s.ID)
			}
			rows[s.ID] = row(rt, s, nil)
		}
		return rows
	}
	rapid.Check(t, func(rt *rapid.T) {
		online := func(on bool) { m.mu.Lock(); m.online = on; m.mu.Unlock() }
		// Every check starts with a computer nobody has read.
		online(true)
		m.listed.Store(nil)
		peer.set(func(p *orcaBotsPeer) { p.calls, p.fail, p.roster = nil, false, proto.OrcaBotRoster{Running: true} })
		h.orcaBots.mu.Lock()
		h.orcaBots.held.Keep(func(string) bool { return false })
		h.orcaBots.mu.Unlock()
		h.discoverOrcaBots(ctx)
		h.agents.Updated("bot_mine", []string{agents.BotSessionKey})
		told()
		app := pull(rt)
		// What the last look left of each bot, by its row, and whether it found the bot there. The one registered by hand
		// has a row from the start, and is known once a roster has had it.
		type looked struct{ there, chat bool }
		last := map[string]looked{}
		look := func() {
			peer.set(func(p *orcaBotsPeer) {
				if m.isOnline() && p.fail {
					return // no answer: everything stays
				}
				mine, known := last["bot_mine:endpoint"]
				if m.isOnline() {
					clear(last) // the roster is all of them
				}
				for id, b := range last {
					last[id] = looked{chat: b.chat}
				}
				if known {
					last["bot_mine:endpoint"] = looked{chat: mine.chat}
				}
				for _, b := range p.roster.Bots {
					id := botSource(string(b.BotID), b.Name) + ":endpoint"
					if b.BotID == "bot-1" {
						id = "bot_mine:endpoint"
					}
					if m.isOnline() {
						last[id] = looked{there: true, chat: b.HomeSessionID != ""}
					}
				}
			})
		}
		for range rapid.IntRange(1, 30).Draw(rt, "steps") {
			before := said(rt)
			step := rapid.SampledFrom([]string{"change", "change", "change", "another order", "look", "look", "told", "online", "answers", "Orca", "rename the computer", "poll"}).Draw(rt, "step")
			switch step {
			case "change":
				var roster proto.OrcaBotRoster
				peer.set(func(p *orcaBotsPeer) { roster = p.roster })
				if roster.Running { // drawn outside the peer's lock: a run that is cut short ends in a draw
					roster.Bots = changeOrcaBot(rt, slices.Clone(roster.Bots))
					peer.set(func(p *orcaBotsPeer) { p.roster = roster })
				}
			case "another order":
				var roster proto.OrcaBotRoster
				peer.set(func(p *orcaBotsPeer) { roster = p.roster })
				roster.Bots = rapid.Permutation(roster.Bots).Draw(rt, "order")
				peer.set(func(p *orcaBotsPeer) { p.roster = roster })
			case "look":
				h.discoverOrcaBots(ctx)
				look()
			case "told":
				if h.readsOrcaBots(m) {
					h.readOrcaBots(ctx, m)
					look()
				}
			case "online":
				online(!m.isOnline())
			case "answers":
				peer.set(func(p *orcaBotsPeer) { p.fail = !p.fail })
			case "Orca":
				peer.set(func(p *orcaBotsPeer) {
					if p.roster.Running = !p.roster.Running; !p.roster.Running {
						p.roster.Bots = nil
					}
				})
			case "rename the computer":
				m.listed.Store(&MachineConfig{ID: "machine-b", Name: rapid.SampledFrom([]string{"Studio", "Laptop"}).Draw(rt, "computer")})
			case "poll":
				h.agents.PollOnce(ctx)
			}
			now := said(rt)
			for id, said := range now {
				b, known := last[id]
				if !known && (id != "bot_mine:endpoint" || strings.Contains(said, `"bot":`)) {
					rt.Fatalf("%s: a row of a bot no look found: %s", step, said)
				}
				if known && strings.Contains(said, `"status":"unavailable"`) == (b.there && b.chat) {
					rt.Fatalf("%s: the last look left %+v, the row says %s", step, b, said)
				}
			}
			for id := range last {
				if now[id] == "" {
					rt.Fatalf("%s: %s has no row", step, id)
				}
			}
			for _, e := range told() {
				ids := e["session_ids"].([]any)
				if len(ids) == 0 { // the list itself: a bot came, went or has another name
					if maps.Equal(before, now) {
						rt.Fatalf("%s: told of the whole list, which is as it was", step)
					}
					app = pull(rt)
				}
				for _, x := range ids {
					id := x.(string)
					if before[id] == now[id] {
						rt.Fatalf("%s: told of %s, whose row is as it was: %s", step, id, now[id])
					}
					s, err := h.agents.Session(ctx, id)
					if now[id] == "" { // replaced or gone meanwhile: the list says so
						delete(app, id)
						continue
					}
					app[id] = row(rt, s, err)
				}
			}
			if !maps.Equal(app, now) {
				rt.Fatalf("%s: the app shows\n%v\nbut the rows say\n%v", step, app, now)
			}
		}
	})
}

func TestRapidOrcaBotReadsMissNothing(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var d orcaBotDiscovery
		said, read := 0, 0           // the last change told of, and the last one a finished read has seen
		reading, started := false, 0 // whether a read is under way, and the last change told of as it began
		end := func() bool {         // the read ends; whether it goes on with another
			read = started
			again := d.readAgain("machine-b", true)
			if !again {
				reading = false
			}
			started = said
			return again
		}
		for range rapid.IntRange(1, 40).Draw(rt, "steps") {
			if !reading || rapid.Bool().Draw(rt, "told") {
				said++
				if began := d.beginRead("machine-b"); began == reading {
					rt.Fatalf("told while a read is under way (%v): another began: %v", reading, began)
				} else if began {
					reading, started = true, said
				}
			} else if !end() && read != said {
				rt.Fatalf("the reads ended at change %d of %d", read, said)
			}
		}
		for n := 0; reading; n++ { // nobody says anything more: one read under way, and one for what came during it
			if n == 2 {
				rt.Fatal("it reads on, though nothing more was said")
			}
			end()
		}
		if read != said || len(d.reading) != 0 {
			rt.Fatalf("read %d of %d, still reading %v", read, said, d.reading)
		}
		if !d.beginRead("machine-b") || d.beginRead("machine-b") || d.readAgain("machine-b", false) || len(d.reading) != 0 {
			rt.Fatal("a manager that stops reads on")
		}
	})
}
