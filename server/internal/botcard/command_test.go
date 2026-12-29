package botcard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// commandChat is a text channel and the core behind it: what the commands read, and what they did.
type commandChat struct {
	conversations []proto.Session
	devices       []assistantwire.Device
	sessions      map[string][]proto.Session
	catalog       assistantwire.ChatModelCatalog
	switched      assistantwire.ChatModelSwitchResult
	startErr      error

	target    assistantwire.ChatTarget
	resolved  assistantwire.ChatResolved
	targetErr error
	routeErr  error
	pending   bool
	thread    bool
	draws     []string

	did     []string // what was done, in order: route, once, start, stop, switch
	routes  []assistantwire.ChatTarget
	started map[string]any
	follows []channel.Run
	query   assistantwire.ChatModelQuery
	req     assistantwire.ChatModelSwitchReq
	said    []string
	drawn   []string
}

func (c *commandChat) Conversations(context.Context) ([]proto.Session, string) {
	return c.conversations, "main"
}
func (c *commandChat) ConversationName(sess proto.Session, _ string) string { return sess.Title }
func (c *commandChat) Devices(context.Context) []assistantwire.Device       { return c.devices }
func (c *commandChat) Device(_ context.Context, id string) (assistantwire.Device, bool) {
	i := slices.IndexFunc(c.devices, func(d assistantwire.Device) bool { return d.ID == id })
	if i < 0 {
		return assistantwire.Device{}, false
	}
	return c.devices[i], true
}
func (c *commandChat) Sessions(_ context.Context, machine string) ([]proto.Session, error) {
	return c.sessions[machine], nil
}
func (c *commandChat) UseHerdrTabName(context.Context) bool                    { return false }
func (c *commandChat) SessionNamesAs(s proto.Session, _ bool) (string, string) { return s.Title, "" }
func (c *commandChat) MainChat(context.Context) (string, string)               { return "main", "m2" }
func (c *commandChat) TasksOverview(context.Context) (cards []*Card, t []string) {
	return nil, []string{"one", "two"}
}
func (c *commandChat) SessionModelCatalog(_ context.Context, q assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
	c.query = q
	return c.catalog, nil
}
func (c *commandChat) SwitchSessionModel(_ context.Context, q assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error) {
	c.did, c.req = append(c.did, "switch"), q
	return c.switched, nil
}
func (c *commandChat) StartAgent(_ context.Context, machine string, params map[string]any) (proto.Session, error) {
	c.did, c.started = append(c.did, "start "+machine), params
	return proto.Session{SessionID: "new", Cwd: "/work"}, c.startErr
}

func (c *commandChat) Target(context.Context) (assistantwire.ChatTarget, assistantwire.ChatResolved, error) {
	return c.target, c.resolved, c.targetErr
}
func (c *commandChat) Route(_ context.Context, t assistantwire.ChatTarget) error {
	c.did, c.routes = append(c.did, "route"), append(c.routes, t)
	return c.routeErr
}
func (c *commandChat) Follow(_ context.Context, r *channel.Run) {
	c.did, c.follows = append(c.did, "follow"), append(c.follows, *r)
}
func (c *commandChat) InThread() bool { return c.thread }
func (c *commandChat) Draw(_ context.Context, cmd, rest string) bool {
	if !slices.Contains(c.draws, cmd) {
		return false
	}
	c.drawn = append(c.drawn, strings.TrimSpace(cmd+" "+rest))
	return true
}
func (c *commandChat) Reply(_ context.Context, text string)     { c.said = append(c.said, text) }
func (c *commandChat) Once(context.Context) error               { c.did = append(c.did, "once"); return nil }
func (c *commandChat) Waiting() channel.Waiting                 { return channel.Waiting{Answers: 1, Asks: 2} }
func (c *commandChat) TurnPending(machine, session string) bool { return c.pending }
func (c *commandChat) Stop(context.Context, assistantwire.ChatResolved) (string, error) {
	c.did = append(c.did, "stop")
	return "stopped it", nil
}

var everything = assistantwire.FeishuFeatures{Main: true, Agents: true}

func newCommandChat() *commandChat {
	now := time.Now()
	return &commandChat{
		conversations: []proto.Session{{SessionID: "old", MachineID: "m1", Title: "Old chat", UpdatedAt: now.Add(-time.Hour)}, {SessionID: "new", MachineID: "m1", Title: "New chat", UpdatedAt: now}},
		devices:       []assistantwire.Device{{ID: "m1", Name: "Desk", Online: true}, {ID: "m2", Name: "Big Box", Online: true}, {ID: "m3", Name: "Away"}},
		sessions: map[string][]proto.Session{
			"m1": {{SessionID: "idle", Title: "Tidy up", State: proto.StateIdle, UpdatedAt: now}, {SessionID: "chat", Title: "A chat", State: proto.StateWorking, Assistant: true}},
			"m2": {{SessionID: "asks", Title: "Fix login", State: proto.StateNeedsYou, UpdatedAt: now}}},
		target:   assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "m1", SessionID: "s1"},
		resolved: assistantwire.ChatResolved{Machine: "m1", Label: "Topic", Session: proto.Session{SessionID: "s1", MachineID: "m1", State: proto.StateWorking}},
	}
}

func (c *commandChat) run(t testing.TB, f assistantwire.FeishuFeatures, text string) (bool, string, error) {
	t.Helper()
	c.did, c.said, c.routes, c.drawn, c.follows = nil, nil, nil, nil, nil
	return RunCommand(t.Context(), i18n.En, f, c, c, "om_1", text)
}

// say runs a command that must be answered with one text.
func (c *commandChat) say(t testing.TB, text string) string {
	t.Helper()
	if handled, rest, err := c.run(t, everything, text); !handled || rest != "" || err != nil || len(c.said) != 1 {
		t.Fatalf("%s: handled=%v rest=%q err=%v said=%q", text, handled, rest, err, c.said)
	}
	return c.said[0]
}

func has(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Fatalf("%q does not say %q", got, w)
		}
	}
}

func card(key string, args ...i18n.Args) string {
	return i18n.T(i18n.En, "assistant-feishu_cards."+key, args...)
}

func TestCommandListsPickByNumber(t *testing.T) {
	c := newCommandChat()
	has(t, c.say(t, "/list"), "1. New chat", "2. Old chat")
	has(t, c.say(t, "/list 2"), "Old chat")
	if want := (assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "m1", SessionID: "old"}); !slices.Equal(c.routes, []assistantwire.ChatTarget{want}) {
		t.Fatalf("/list 2 went to %+v", c.routes)
	}
	has(t, c.say(t, "/list 3"), "1. New chat") // no such row: the list again
	got := c.say(t, "/agents")
	has(t, got, "1. Fix login · Big Box · Needs you", "2. Tidy up · Desk")
	if strings.Contains(got, "A chat") || len(c.routes) != 0 {
		t.Fatalf("/agents: %q, routes %+v", got, c.routes)
	}
	// A filtered row keeps the number it is picked by.
	if got = c.say(t, "/agents tidy"); !strings.Contains(got, "2. Tidy up") || strings.Contains(got, "Fix login") {
		t.Fatalf("/agents tidy: %q", got)
	}
	has(t, c.say(t, "/agents 2"), "Tidy up · Desk")
	if want := (assistantwire.ChatTarget{Kind: assistantwire.ChatAgent, MachineID: "m1", SessionID: "idle"}); !slices.Equal(c.routes, []assistantwire.ChatTarget{want}) {
		t.Fatalf("/agents 2 went to %+v", c.routes)
	}
	if got = c.say(t, "/agents nothing"); got != card("no_agents") {
		t.Fatalf("no match: %q", got)
	}
}

// A filter finds an agent wherever it is in the list, and the number before it picks it.
func TestCommandAgentsFilterReachesPastTheFirstRows(t *testing.T) {
	c, now := newCommandChat(), time.Now()
	c.sessions = map[string][]proto.Session{}
	for i := range 26 {
		title := "Other"
		if i >= 13 {
			title = "Deploy"
		}
		c.sessions["m1"] = append(c.sessions["m1"], proto.Session{SessionID: fmt.Sprint("s", i+1), Title: title, State: proto.StateWorking, UpdatedAt: now.Add(-time.Duration(i) * time.Minute)})
	}
	got := c.say(t, "/agents deploy")
	has(t, got, "\n14. Deploy", "\n23. Deploy", card("more_agents", i18n.Args{"count": 3}))
	if strings.Contains(got, "Other") || strings.Contains(got, "\n24. ") {
		t.Fatalf("/agents deploy: %q", got)
	}
	c.say(t, "/agents 23")
	if len(c.routes) != 1 || c.routes[0].SessionID != "s23" {
		t.Fatalf("/agents 23 went to %+v", c.routes)
	}
	has(t, c.say(t, "/agents"), "\n10. Other", card("more_agents", i18n.Args{"count": 16}))
}

// Whatever the agents and the filter, a number picks that agent of the whole list, so a number shown picks the row it
// stands before, and one past the list only lists.
func TestCommandAgentNumbersRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := newCommandChat()
		c.sessions = map[string][]proto.Session{}
		now := time.Now()
		for i := range rapid.IntRange(0, 14).Draw(rt, "agents") {
			m := rapid.SampledFrom([]string{"m1", "m2", "m3"}).Draw(rt, "machine")
			c.sessions[m] = append(c.sessions[m], proto.Session{SessionID: fmt.Sprint("s", i), Title: fmt.Sprintf("agent-%d-%s", i, rapid.SampledFrom([]string{"red", "blue"}).Draw(rt, "word")),
				State:     rapid.SampledFrom([]string{proto.StateNeedsYou, proto.StateWorking, proto.StateUnread, proto.StateIdle, proto.StateOffline}).Draw(rt, "state"),
				UpdatedAt: now.Add(-time.Duration(i) * time.Second)})
		}
		list := c.say(t, strings.TrimSpace("/agents "+rapid.SampledFrom([]string{"", "red", "desk"}).Draw(rt, "query")))
		n := rapid.IntRange(-1, 16).Draw(rt, "number")
		_, row, shown := strings.Cut("\n"+list, fmt.Sprintf("\n%d. ", n))
		all, _ := RecentAgents(t.Context(), c, "")
		c.say(t, fmt.Sprintf("/agents %d", n))
		if shown {
			title, _, _ := strings.Cut(row, " · ")
			if len(c.routes) != 1 || !strings.HasPrefix(title, "agent-"+strings.TrimPrefix(c.routes[0].SessionID, "s")+"-") {
				rt.Fatalf("%d in %q went to %+v", n, list, c.routes)
			}
		}
		if picks := n >= 1 && n <= len(all); picks != (len(c.routes) == 1) || picks && c.routes[0].SessionID != all[n-1].SessionID {
			rt.Fatalf("%d of %d agents went to %+v", n, len(all), c.routes)
		}
	})
}

func TestCommandStart(t *testing.T) {
	c := newCommandChat()
	for text, want := range map[string]struct{ machine, prompt string }{
		"/start fix it":          {"m2", "fix it"}, // the main conversation's computer
		"/start desk fix it":     {"m1", "fix it"},
		"/start Big Box\nfix it": {"m2", "fix it"},
		"/start deskop fix it":   {"m2", "deskop fix it"},
		"/start away fix it":     {"m2", "away fix it"}, // not online: words
	} {
		has(t, c.say(t, text), "/work")
		if len(c.follows) != 1 || c.follows[0].MachineID != want.machine || c.follows[0].SessionID != "new" || !c.follows[0].Head {
			t.Fatalf("%q: follows %+v", text, c.follows)
		}
		if !slices.Equal(c.did, []string{"once", "start " + want.machine, "follow", "route"}) || c.started["prompt"] != want.prompt ||
			c.routes[0] != (assistantwire.ChatTarget{Kind: assistantwire.ChatAgent, MachineID: want.machine, SessionID: "new"}) {
			t.Fatalf("%q: did %q with %v, to %+v", text, c.did, c.started, c.routes)
		}
	}
	for _, text := range []string{"/start", "/start desk"} {
		if has(t, c.say(t, text), "- Desk", "- Big Box"); len(c.did) != 0 {
			t.Fatalf("%q did %q", text, c.did)
		}
	}
	c.startErr = errors.New("no launcher")
	if got := c.say(t, "/start fix it"); got != card("cannot_start", i18n.Args{"error": "no launcher"}) || len(c.routes)+len(c.follows) != 0 {
		t.Fatalf("failed start: %q, routes %+v", got, c.routes)
	}
	c.devices = c.devices[2:]
	if got := c.say(t, "/start fix it"); got != card("no_machines") || len(c.did) != 0 {
		t.Fatalf("no computer online: %q, did %q", got, c.did)
	}
}

func TestCommandModels(t *testing.T) {
	c := newCommandChat()
	c.catalog = assistantwire.ChatModelCatalog{Launcher: "claude", Current: proto.ExecutionSpec{Model: "one"}, CandidateListed: true,
		Listed: proto.LauncherModels{Models: []proto.AgentModel{{ID: "one"}, {}, {ID: "two"}}}}
	has(t, c.say(t, "/modellist"), "claude", "Current: one", "\n• one\n• two\n")
	if got := c.say(t, "/modelchange"); got != card("model_change_usage") {
		t.Fatalf("no model named: %q", got)
	}
	c.switched.Outcome = assistantwire.ChatSwitched
	if got := c.say(t, "/modelchange two"); got != card("model_change_done", i18n.Args{"model": "two"}) || c.query.Candidate != "two" ||
		c.req.Patch.Model != "two" || c.req.ListedLauncher != "claude" || c.req.MessageID != "om_1" || c.req.Target != c.target {
		t.Fatalf("switch: %q, asked %+v, then %+v", got, c.query, c.req)
	}
	// A refusal says why and what can be picked instead.
	c.switched = assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatRefused, ReasonKey: "assistant-feishu_cards.model_cooling",
		Alternatives: []proto.ExecutionSpec{{Runtime: "codex", Model: "three", Effort: "high"}, {Model: "four"}}}
	if got := c.say(t, "/modelchange two"); got != card("model_cooling")+"\n• codex three high\n• four" {
		t.Fatalf("refused: %q", got)
	}
	c.catalog.CandidateListed = false
	if got := c.say(t, "/modelchange two"); got != card("model_change_unknown", i18n.Args{"model": "two"}) || len(c.did) != 0 {
		t.Fatalf("not listed: %q, did %q", got, c.did)
	}
	for range 2000 {
		c.catalog.Listed.Models = append(c.catalog.Listed.Models, proto.AgentModel{ID: "a-long-model-name"})
	}
	if got := c.say(t, "/modellist"); !strings.Contains(got, card("model_list_truncated")) || len(got) > modelListMost+500 {
		t.Fatalf("a long list is %d bytes", len(got))
	}
	// Only a Persona conversation that exists has a model to change.
	for name, set := range map[string]func(){
		"model_new":         func() { c.resolved.IsNew = true },
		"model_unavailable": func() { c.target.Kind = assistantwire.ChatAgent },
	} {
		c = newCommandChat()
		set()
		for _, text := range []string{"/modellist", "/modelchange two"} {
			if got := c.say(t, text); got != card(name) || c.query.Lang != "" {
				t.Fatalf("%s, %s: %q, asked %+v", name, text, got, c.query)
			}
		}
	}
	c = newCommandChat()
	c.targetErr = errors.New("gone")
	if got := c.say(t, "/modellist"); got != card("model_unavailable") {
		t.Fatalf("no target: %q", got)
	}
}

// /stop interrupts exactly when the conversation has a turn: its state says so, or cannot say that it is over, or the
// channel sent it a message that was not seen working yet.
func TestCommandStopRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := newCommandChat()
		c.resolved.IsNew, c.pending = rapid.Bool().Draw(rt, "new"), rapid.Bool().Draw(rt, "pending")
		c.resolved.Session.Starting = rapid.Bool().Draw(rt, "starting")
		c.resolved.Session.State = rapid.SampledFrom([]string{"", proto.StateNeedsYou, proto.StateWorking, proto.StateUnread, proto.StateIdle, proto.StateOffline, proto.StateUnknown}).Draw(rt, "state")
		over := !c.resolved.Session.Starting && (c.resolved.Session.State == proto.StateIdle || c.resolved.Session.State == proto.StateUnread)
		got := c.say(t, "/stop")
		if runs := !c.resolved.IsNew && (!over || c.pending); runs != slices.Equal(c.did, []string{"once", "stop"}) || !runs && (got != card("nothing_running") || len(c.did) != 0) {
			rt.Fatalf("%+v pending=%v: %q, did %q", c.resolved, c.pending, got, c.did)
		}
	})
}

func TestCommandTargetErrors(t *testing.T) {
	c := newCommandChat()
	c.targetErr = fmt.Errorf("%w: closed", ErrTargetGone)
	if got := c.say(t, "/stop"); got != card("nothing_running") {
		t.Fatalf("gone: %q", got)
	}
	has(t, c.say(t, "/status"), i18n.T(i18n.En, "assistant-feishu.not_found"))
	c.targetErr = errors.New("no connection")
	if handled, _, err := c.run(t, everything, "/stop"); !handled || err == nil || !slices.Equal(c.said, []string{card("not_stopped", i18n.Args{"error": "no connection"})}) {
		t.Fatalf("unknown: handled=%v err=%v said=%q", handled, err, c.said)
	}
	c.targetErr = fmt.Errorf("%w: later", ErrCommandAborted)
	for _, text := range []string{"/stop", "/status", "/modellist"} {
		if _, _, err := c.run(t, everything, text); !errors.Is(err, ErrCommandAborted) || len(c.said)+len(c.did) != 0 {
			t.Fatalf("%s: err=%v said=%q did=%q", text, err, c.said, c.did)
		}
	}
}

func TestCommandSwitches(t *testing.T) {
	c := newCommandChat()
	mainOnly, agentsOnly := assistantwire.FeishuFeatures{Main: true}, assistantwire.FeishuFeatures{Agents: true}
	for _, tc := range []struct {
		f      assistantwire.FeishuFeatures
		key    string
		agent  bool
		inputs []string
	}{
		{agentsOnly, "assistant-feishu_cards.main_off", false, []string{"/main", "/new", "/new hello", "/list", "/list 1", "/modellist", "/modelchange two"}},
		{mainOnly, "assistant-feishu_cards.agents_off", false, []string{"/agents", "/agents 1", "/start fix it"}},
		{agentsOnly, "assistant-feishu.main_off_agents_on", false, []string{"/stop", "/status"}},
		{mainOnly, "assistant-feishu.agents_off", true, []string{"/stop", "/status"}},
	} {
		if c.target.Kind = assistantwire.ChatPersona; tc.agent {
			c.target.Kind = assistantwire.ChatAgent
		}
		for _, text := range tc.inputs {
			if handled, _, err := c.run(t, tc.f, text); !handled || err != nil || !slices.Equal(c.said, []string{i18n.T(i18n.En, tc.key)}) || len(c.did) != 0 {
				t.Fatalf("%s: handled=%v err=%v said=%q did=%q", text, handled, err, c.said, c.did)
			}
		}
	}
}

func TestCommandRoutesAndUnknown(t *testing.T) {
	c := newCommandChat()
	for text, kind := range map[string]string{"/main": assistantwire.ChatMain, "/persona": assistantwire.ChatMain, "/new": assistantwire.ChatPersona} {
		if c.say(t, text); !slices.Equal(c.routes, []assistantwire.ChatTarget{{Kind: kind}}) {
			t.Fatalf("%s went to %+v", text, c.routes)
		}
	}
	c.thread = true
	if got := c.say(t, "/new"); got != i18n.T(i18n.En, "assistant-channels_plugin.thread_next_is_new") {
		t.Fatalf("/new in a thread: %q", got)
	}
	if handled, rest, err := c.run(t, everything, "/new --task hello"); handled || rest != "--task hello" || err != nil || len(c.routes) != 1 {
		t.Fatalf("/new with words: handled=%v rest=%q err=%v routes=%+v", handled, rest, err, c.routes)
	}
	c.routeErr = errors.New("not saved")
	if handled, rest, err := c.run(t, everything, "/new hello"); !handled || rest != "" || err == nil {
		t.Fatalf("/new that was not saved: handled=%v rest=%q err=%v", handled, rest, err)
	}
	for _, text := range []string{"/compact  now", "//stop", "hello", "/read this"} {
		if handled, rest, err := c.run(t, everything, text); handled || rest != text || err != nil || len(c.said)+len(c.did) != 0 {
			t.Fatalf("%q: handled=%v rest=%q err=%v", text, handled, rest, err)
		}
	}
	has(t, c.say(t, "/status"), "Topic", "1 answer", "2 questions")
	has(t, c.say(t, "/tasks"), "one\n\ntwo")
	has(t, c.say(t, "/help"), "/new", "/list", "/agents", "/start", "/tasks", "/modellist")
}

// A channel's own card stands in for the text, after the same switches.
func TestCommandDrawnByTheChannel(t *testing.T) {
	c := newCommandChat()
	c.draws = []string{"/help", "/list", "/agents", "/start", "/status", "/tasks"}
	for text, want := range map[string]string{"/help": "/help", "/list 1": "/list", "/agents red": "/agents red", "/start fix it": "/start fix it", "/status": "/status", "/tasks": "/tasks"} {
		if handled, _, err := c.run(t, everything, text); !handled || err != nil || !slices.Equal(c.drawn, []string{want}) || len(c.said)+len(c.did) != 0 {
			t.Fatalf("%s: handled=%v err=%v drawn=%q said=%q did=%q", text, handled, err, c.drawn, c.said, c.did)
		}
	}
}
