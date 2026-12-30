package orcahost

// Property test for what the node answers of a computer's Orca bots (roster.go). A small model of the bots, told as a
// person would (who does what, what waits on whom, what was said last), is shown to the real reader through the fake
// Orca, and the roster has to agree with it after every change:
//   - a bot is there once, sorted by name, whatever order Orca lists things in;
//   - what waits on the owner, and what is open, are the items' own states, and the question is one that waits. A
//     question the owner answered in Persona waits no more once the bot has the answer, though Orca lists and counts it;
//     one handed back, one whose answer did not arrive or is on its way, and the item's next question do (#41425);
//   - a bot is stopped, works or rests as the chats of its folder do;
//   - its last words are the last ones with words in them;
//   - what the reader remembers of earlier reads never shows, nor does an Orca without bots.list.

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// modelChat is a chat in a bot's folder. listed: Orca lists it with the workspaces, which it does from its first turn.
type modelChat struct {
	id, agent, state string
	listed           bool
	since, moved     int
	said             []string // its replies, the newest last
	hidesSilence     bool     // this Orca leaves a reply without words out of the row, instead of showing the marker
}

// modelItem is an item of a bot. asked: when it asked its question; later: its owner put it off; answer: what became of
// the owner's answer in Persona to the question, "" while there is none.
type modelItem struct {
	uid, status, question string
	asked                 int
	later                 bool
	answer                string
}

const (
	botHasIt   = "the bot has it"
	handedBack = "handed back"
	notArrived = "did not arrive"
	stillSent  = "on its way"
)

type modelBot struct {
	id, agent string
	paused    bool
	home      *modelChat // nil: nobody has opened it yet
	runs      []*modelChat
	items     []modelItem // the newest activity first
	waited    bool        // at the last look something waited on its owner
}

func (b *modelBot) name() string { return "Bot " + b.id }

// folder are the chats Orca lists in the bot's folder.
func (b *modelBot) folder() []*modelChat {
	var out []*modelChat
	for _, c := range append([]*modelChat{b.home}, b.runs...) {
		if c != nil && c.listed {
			out = append(out, c)
		}
	}
	return out
}

func (b *modelBot) count(of func(it modelItem) bool) (n int) {
	for _, it := range b.items {
		if of(it) {
			n++
		}
	}
	return n
}

func (it modelItem) open() bool { return it.status != "done" && it.status != "canceled" }

// waits: Orca lists and counts it as waiting on the owner. asks: it still is, for the owner.
func (it modelItem) waits() bool { return it.status == "needs_you" && !it.later }
func (it modelItem) asks() bool  { return it.waits() && it.answer != botHasIt }

// event is Orca's id of the item's question.
func (it modelItem) event() string { return fmt.Sprintf("e%d", it.asked) }

// kept is what the bridge keeps of the item's question, if anything.
func (it modelItem) kept(bot string) []orcawire.BotQuestion {
	q := orcawire.BotQuestion{Key: it.uid + "/" + it.event(), Bot: bot}
	switch it.answer {
	case botHasIt:
		q.Done, q.Reached = true, true
	case handedBack:
		q.Done = true
	case notArrived:
		q.Attempt, q.Failed = 1, "Why not."
	case stillSent:
		q.Answer = &orcawire.BotAnswer{Card: "card", Words: "Yes"}
	default:
		return nil
	}
	return []orcawire.BotQuestion{q}
}

// modelOrca has the fake Orca answer for m's bots.
type modelOrca struct {
	*orcarttest.Fake
	bots  []*modelBot
	older bool                   // it has no bots.list
	stale []orcawire.BotQuestion // what the bridge kept of questions Orca no longer asks, until its next read of the bots
}

// kept is what the bridge keeps of the bots' questions.
func (m *modelOrca) kept() []orcawire.BotQuestion {
	kept := slices.Clone(m.stale)
	for _, b := range m.bots {
		for _, it := range b.items {
			kept = append(kept, it.kept(b.id)...)
		}
	}
	return kept
}

func newModelOrca(t testing.TB) *modelOrca {
	m := &modelOrca{Fake: orcarttest.New(t)}
	bot := func(p orcarttest.Params) *modelBot {
		return m.bots[slices.IndexFunc(m.bots, func(b *modelBot) bool { return b.id == p["botId"] })]
	}
	row := func(b *modelBot) orcarttest.Params {
		return orcarttest.Params{"id": b.id, "name": b.name(), "agent": b.agent, "paused": b.paused}
	}
	m.Handle("bots.roster", func(orcarttest.Params) any {
		rows := []any{}
		for _, b := range m.bots {
			r := row(b)
			r["linked"], r["specialty"] = []any{}, "Does "+b.id
			rows = append(rows, r)
		}
		return orcarttest.Params{"bots": rows}
	})
	m.Handle("bots.list", func(orcarttest.Params) any {
		if m.older {
			return orcarttest.Fail{Code: "method_not_found"}
		}
		rows, needs := []any{}, map[string]any{}
		for _, b := range m.bots {
			r := row(b)
			r["hostId"], r["folder"], r["folderWorkspaceId"], r["chatSessionId"], r["createdAt"] = "local", b.id, "ws-"+b.id, nil, 10
			if b.home != nil {
				r["chatSessionId"] = b.home.id
			}
			rows = append(rows, r)
			if n := b.count(modelItem.waits); n > 0 {
				needs[b.id] = n
			}
		}
		return orcarttest.Params{"bots": rows, "needsYou": needs}
	})
	m.Handle("bots.chats", func(p orcarttest.Params) any {
		b, chats := bot(p), []any{}
		if b.home != nil {
			chats = append(chats, orcarttest.Params{"id": b.home.id, "title": "Home", "lastActivityAt": 10, "home": true, "closed": false},
				orcarttest.Params{"id": "earlier-" + b.id, "title": "Home", "lastActivityAt": 5, "home": true, "closed": true})
		}
		return orcarttest.Params{"bot": b.name(), "chats": chats}
	})
	m.Handle("bots.items.list", func(p orcarttest.Params) any {
		b, items, counts := bot(p), []any{}, map[string]any{}
		for _, it := range b.items {
			n, _ := counts[it.status].(int)
			counts[it.status] = n + 1
			if !it.open() {
				continue
			}
			r := orcarttest.Params{"uid": it.uid, "status": it.status, "snoozedUntil": nil}
			if it.later {
				r["snoozedUntil"] = time.Now().Add(24 * time.Hour).UnixMilli()
			}
			if it.question != "" {
				r["question"] = orcarttest.Params{"eventId": it.event(), "gist": it.question, "text": it.question,
					"decisions": []any{orcarttest.Params{"question": it.question, "replies": []any{}}}}
			}
			items = append(items, r)
		}
		return orcarttest.Params{"botId": b.id, "botName": b.name(), "items": items, "counts": counts}
	})
	m.Handle("worktree.ps", func(orcarttest.Params) any {
		trees := []any{orcarttest.Worktree("repo::/w/app", "/w/app", "refs/heads/main", orcarttest.Agent("tab1:leaf1", "claude", "working"))}
		for _, b := range m.bots {
			w := orcarttest.Worktree("folder:ws-"+b.id, "/home/example/.orca/bots/"+b.id, "")
			agents := []any{}
			for _, c := range b.folder() {
				words := ""
				if len(c.said) > 0 {
					words = c.said[len(c.said)-1]
				}
				if words == "NO_REPLY" && c.hidesSilence {
					words = ""
				}
				agents = append(agents, rosterRow(c.id, c.agent, c.state, c.moved, c.since, words))
			}
			w["agents"] = agents
			trees = append(trees, w)
		}
		return orcarttest.Params{"worktrees": trees}
	})
	m.Handle("agentSession.history", func(p orcarttest.Params) any {
		items := []any{}
		for _, b := range m.bots {
			if b.home == nil || b.home.id != p["sessionId"] {
				continue
			}
			for i, words := range b.home.said {
				items = append(items, orcarttest.Params{"itemId": fmt.Sprintf("reply-%d", i), "sequence": i + 1, "revision": 1, "observedAt": i + 1,
					"body": orcarttest.Params{"kind": "message", "role": "assistant", "blocks": []any{orcarttest.Params{"type": "text", "text": words}}}})
			}
		}
		return orcarttest.Params{"ok": true, "page": orcarttest.Params{"sessionId": p["sessionId"], "epoch": "e", "items": items, "window": orcarttest.Params{}}}
	})
	return m
}

// change draws one thing that happens to the bots at now. What a bot does to its items moves one of its chats, as in
// Orca; an answer its owner gives there moves none, and one they give in Persona changes nothing that Orca lists.
func (m *modelOrca) change(t *rapid.T, now int) {
	if len(m.bots) == 0 || len(m.bots) < 3 && rapid.IntRange(0, 11).Draw(t, "another bot") == 0 {
		b := &modelBot{id: fmt.Sprintf("b%d", now), agent: rapid.SampledFrom([]string{"claude", "codex", "antigravity"}).Draw(t, "agent")}
		m.bots = append(m.bots, b)
		return
	}
	at := rapid.IntRange(0, len(m.bots)-1).Draw(t, "bot")
	b := m.bots[at]
	what := []string{"reply", "reply", "reply", "reply", "item", "item", "item", "state", "state", "open its chat", "open its chat", "run", "pause", "gone"}
	switch {
	case b.home == nil: // little happens before
		what = append(what, "open its chat", "open its chat", "open its chat", "open its chat")
	case b.waited:
		what = append(what, "its owner answers", "its owner answers", "its owner answers", "its owner answers", "its owner answers",
			"its owner answers in Persona", "its owner answers in Persona", "its owner answers in Persona", "its owner answers in Persona")
	}
	switch rapid.SampledFrom(what).Draw(t, "what") {
	case "its owner answers":
		if i := slices.IndexFunc(b.items, modelItem.waits); i >= 0 {
			b.items[i].status = rapid.SampledFrom([]string{"done", "canceled", "planned"}).Draw(t, "becomes")
		}
	case "its owner answers in Persona":
		if i := slices.IndexFunc(b.items, func(it modelItem) bool {
			return it.status == "needs_you" && it.question != "" && it.answer != botHasIt && it.answer != handedBack
		}); i >= 0 {
			b.items[i].answer = rapid.SampledFrom([]string{botHasIt, botHasIt, botHasIt, handedBack, notArrived, stillSent}).Draw(t, "the answer")
		}
	case "gone":
		m.bots = slices.Delete(m.bots, at, at+1)
	case "pause":
		b.paused = !b.paused
	case "open its chat": // for the first time, or anew: it is listed from its first turn on
		b.home = &modelChat{id: fmt.Sprintf("home-%d", now), agent: b.agent, state: "done", since: now, moved: now,
			listed: rapid.Bool().Draw(t, "listed"), hidesSilence: rapid.Bool().Draw(t, "hides silence")}
	case "run":
		if len(b.runs) < 2 {
			b.runs = append(b.runs, &modelChat{id: fmt.Sprintf("run-%d", now), agent: b.agent, state: "working", listed: true, since: now, moved: now})
		}
	case "reply":
		if b.home != nil {
			b.home.listed, b.home.moved = true, now
			b.home.said = append(b.home.said, rapid.SampledFrom([]string{"NO_REPLY", "NO_REPLY", "Done.", "Looking.", "All green."}).Draw(t, "words"))
		}
	case "state":
		if chats := b.folder(); len(chats) > 0 {
			c := chats[rapid.IntRange(0, len(chats)-1).Draw(t, "chat")]
			c.state, c.since, c.moved = rapid.SampledFrom([]string{"working", "blocked", "waiting", "done"}).Draw(t, "state"), now, now
		}
	case "item":
		chats := b.folder()
		if len(chats) == 0 {
			return
		}
		status := rapid.SampledFrom([]string{"planned", "working", "waiting", "needs_you", "needs_you", "needs_you", "done", "done", "canceled"}).Draw(t, "status")
		later := status == "needs_you" && rapid.IntRange(0, 3).Draw(t, "put off") == 0
		question := rapid.SampledFrom([]string{"", fmt.Sprintf("Question %d?", now)}).Draw(t, "question")
		if len(b.items) == 0 || len(b.items) < 3 && rapid.Bool().Draw(t, "another item") {
			b.items = slices.Insert(b.items, 0, modelItem{uid: fmt.Sprintf("i%d", now), status: status, question: question, asked: now, later: later})
		} else {
			i := rapid.IntRange(0, len(b.items)-1).Draw(t, "which")
			it := b.items[i]
			m.stale = append(m.stale, it.kept(b.id)...)
			it.status, it.question, it.asked, it.later, it.answer = status, question, now, later, ""
			b.items = slices.Insert(slices.Delete(b.items, i, i+1), 0, it)
		}
		chats[0].moved = now
	}
}

// agree checks the roster against the model.
func (m *modelOrca) agree(t *rapid.T, roster []proto.OrcaBot, sessions map[string]string) {
	if len(roster) != len(m.bots) || !slices.IsSortedFunc(roster, func(a, b proto.OrcaBot) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatalf("%d bots in the roster %+v, there are %d", len(roster), roster, len(m.bots))
	}
	for _, b := range m.bots {
		i := slices.IndexFunc(roster, func(got proto.OrcaBot) bool { return string(got.BotID) == b.id })
		if i < 0 {
			t.Fatalf("%s is not in the roster %+v", b.id, roster)
		}
		got := roster[i]
		if got.Name != b.name() || got.Paused != b.paused || got.Specialty != "Does "+b.id {
			t.Fatalf("%+v for %+v", got, b)
		}

		// Its items: how many wait and are open, and a question of one that waits, the newest that asks.
		var asks string
		for _, it := range slices.Backward(b.items) {
			if it.asks() && it.question != "" {
				asks = it.question
			}
		}
		if got.NeedsYou != b.count(modelItem.asks) || got.Open != b.count(modelItem.open) || got.Ask != asks {
			t.Fatalf("%d wait, %d open, asks %q for the items %+v", got.NeedsYou, got.Open, got.Ask, b.items)
		}

		// Its Home Chat: the session, and once Orca lists it the folder, the Agent, the words and when it last turned.
		home, session, folder, agent, words := "", "", "", b.agent, ""
		if b.home != nil {
			home, session = b.home.id, sessions[b.home.id]
			if b.home.listed {
				folder, agent = "/home/example/.orca/bots/"+b.id, b.home.agent
				for _, said := range b.home.said {
					if said != "NO_REPLY" {
						words = said
					}
				}
			}
		}
		if string(got.HomeSessionID) != home || string(got.SessionID) != session || got.Folder != folder || got.Agent != agent || got.LastSaid != words {
			t.Fatalf("%+v for the Home Chat %+v", got, b.home)
		}
		if known := map[string]string{"antigravity": "Antigravity"}[agent]; got.AgentLabel != known {
			t.Fatalf("%q is called %q", agent, got.AgentLabel)
		}
		if folder != "" && got.LastActiveMs != int64(b.home.since) {
			t.Fatalf("last active at %d, its Home Chat turned at %d", got.LastActiveMs, b.home.since)
		}

		// What its chats do. An Orca without bots.list says which folder is the bot's only through its Home Chat.
		does := map[string]int{}
		if !m.older || folder != "" {
			for _, c := range b.folder() {
				does[c.state]++
			}
		}
		if !got.State.Valid() {
			t.Fatalf("invalid bot state %q", got.State)
		}
		stopped, works := does["blocked"]+does["waiting"] > 0, does["working"] > 0
		for state, holds := range map[proto.OrcaBotState]bool{proto.OrcaBotStateBlocked: stopped, proto.OrcaBotStateWorking: works && !stopped,
			proto.OrcaBotStateIdle: len(does) > 0 && !works && !stopped, proto.OrcaBotStateUnknown: len(does) == 0} {
			if (got.State == state) != holds {
				t.Fatalf("it is %q while its chats are %v", got.State, does)
			}
		}
	}
}

// Found by TestRapidBotRosterAgreesWithItsOrca: between two looks a bot's chat was opened, made an item and was reset. The
// new Home Chat has not begun, so none of the bot's chats says that anything happened; its open item counts all the same.
func TestBotRosterCountsAgainForAnotherHomeChat(t *testing.T) {
	m := newModelOrca(t)
	b := &modelBot{id: "b1", agent: "claude"}
	m.bots = []*modelBot{b}
	c, r := &orcart.Client{MetaPath: m.MetaPath}, new(BotRoster)
	for want := range 2 {
		roster, err := r.Read(t.Context(), c, nil, nil)
		if err != nil || len(roster.Bots) != 1 || roster.Bots[0].Open != want {
			t.Fatalf("roster %+v %v, want %d open", roster, err, want)
		}
		b.home, b.items = &modelChat{id: "home-2", agent: "claude", state: "done"}, []modelItem{{uid: "i1", status: "planned"}}
	}
}

func TestRapidBotRosterAgreesWithItsOrca(t *testing.T) {
	m := newModelOrca(t)
	c := &orcart.Client{MetaPath: m.MetaPath}
	rapid.Check(t, func(t *rapid.T) {
		m.bots, m.older, m.stale = nil, false, nil
		read := func(r *BotRoster, sessions map[string]string) []proto.OrcaBot {
			roster, err := r.Read(t.Context(), c, sessions, m.kept())
			if err != nil || !roster.Running {
				t.Fatalf("roster %+v %v", roster, err)
			}
			for i := range roster.Bots {
				roster.Bots[i].HomeTitle = "" // only an Orca without bots.list says it
			}
			return roster.Bots
		}
		var own BotRoster // the node's own, which remembers
		now := 100
		for range rapid.IntRange(1, 25).Draw(t, "looks") {
			for range rapid.IntRange(0, 3).Draw(t, "changes") {
				now++
				m.change(t, now)
			}
			sessions := map[string]string{}
			for _, b := range m.bots {
				if b.home != nil && rapid.Bool().Draw(t, "the bridge lists it") {
					sessions[b.home.id] = "persona-" + b.home.id
				}
			}
			m.older = rapid.IntRange(0, 3).Draw(t, "an older Orca") == 0
			if rapid.Bool().Draw(t, "the bridge has read the bots") {
				m.stale = nil
			}
			roster := read(&own, sessions)
			m.agree(t, roster, sessions)
			for _, b := range m.bots {
				b.waited = b.count(modelItem.waits) > 0
			}
			m.bots = rapid.Permutation(m.bots).Draw(t, "another order")
			if again := read(new(BotRoster), sessions); !reflect.DeepEqual(roster, again) {
				t.Fatalf("one that remembers says\n%+v\none that does not, with the bots in another order\n%+v", roster, again)
			}
		}
	})
	if bad := m.Invalid(); len(bad) > 0 {
		t.Errorf("Orca's schema refused %v", bad)
	}
}
