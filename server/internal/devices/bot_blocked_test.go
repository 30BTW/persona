package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// botNode is a node that lists a bot's Home Chat, home, in /bots/helper, a side chat of the bot's, side, which works in /work/site, a
// chat of nobody's there, plain, and the Home Chat of a second bot, second, in /bots/second.
func botNode() *heldNode {
	chat := func(bot proto.BotID, folder string, home bool) proto.Session {
		return proto.Session{Cwd: folder, Hierarchy: &proto.SessionHierarchy{Bot: &proto.BotRef{ID: bot, Name: "Helper", Home: home}}}
	}
	return &heldNode{listed: []string{"home", "side", "plain", "second"}, bots: map[string]proto.Session{"home": chat("b1", "/bots/helper", true),
		"side": chat("b1", "/work/site", false), "plain": {Cwd: "/work/site"}, "second": chat("b2", "/bots/second", true)}}
}

// block has m's rules block folder; "" lifts them.
func block(t *testing.T, m *Machine, folder string) {
	t.Helper()
	rules := []proto.HiddenAgentDir{{Pattern: "/bots/hidden", Enabled: true, Action: proto.AgentDirHide}}
	if folder != "" {
		rules = append(rules, proto.HiddenAgentDir{Pattern: folder, Enabled: true, Action: proto.AgentDirBlock})
	}
	if _, err := m.editHiddenAgentDirs(context.Background(), func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error) { return rules, nil }); err != nil {
		t.Fatal(err)
	}
}

func botBlocked(err error) bool {
	var said *rpc.Error
	var data struct {
		Delivered string `json:"delivered"`
		Retryable *bool  `json:"retryable"`
	}
	return errors.As(err, &said) && said.Code == proto.CodeBotBlocked && json.Unmarshal(said.Data, &data) == nil && data.Delivered == "none" &&
		data.Retryable != nil && !*data.Retryable &&
		!strings.Contains(said.Message, "/") && !strings.Contains(said.Message, "Helper")
}

func callAbout(d *Devices, machine, method, session string) error {
	params, _ := json.Marshal(map[string]any{"session_id": session, "text": "hello", "client_msg_id": method + session})
	_, err := d.Call(context.Background(), devicewire.NodeCall{MachineID: machine, Method: method, Params: params, TimeoutMS: 2000,
		Caller: &devicewire.Caller{Kind: "device", CredentialID: "phone"}})
	return err
}

// Every call about a chat of a blocked bot is refused here, on that computer alone, before its node hears of it: this node knows
// of no rule. A computer that lists the chats no more, or is away, is no reason to forget whose they are.
func TestACallAboutABlockedBotIsRefused(t *testing.T) {
	d, _ := heldDevices(t, newHeldMem(), time.Hour)
	up := make(chan struct{})
	close(up)
	nodes, machines := map[string]*heldNode{"mac": botNode(), "win": botNode()}, map[string]*Machine{}
	for id, n := range nodes {
		machines[id] = laterMachine(t, d, id, id, n, up)
	}
	eventually(t, 5*time.Second, "the lists", func() bool { return len(machines["mac"].sessionList()) == 4 && len(machines["win"].sessionList()) == 4 })
	m, reads := machines["mac"], []string{"session.items", "session.info", "session.send", "session.fork", "session.watch", "a.call.of.tomorrow"}
	want := func(what, machine string, refused ...string) {
		t.Helper()
		before := len(nodes[machine].sent())
		sent := 0
		for _, session := range []string{"home", "side", "plain", "second", "unknown"} {
			for _, method := range reads {
				err := callAbout(d, machine, method, session)
				if got := botBlocked(err); got != slices.Contains(refused, session) || !got && err != nil {
					t.Errorf("%s: %s of %s: %v", what, method, session, err)
				} else if !got && method == "session.send" {
					sent++
				}
			}
			for _, method := range []string{"session.interrupt", "session.queue.withdraw", "session.unwatch"} {
				if err := callAbout(d, machine, method, session); err != nil {
					t.Errorf("%s: %s of %s: %v", what, method, session, err)
				}
			}
			if _, got := d.BlockedBotChat(machine, session, ""); got != slices.Contains(refused, session) {
				t.Errorf("%s: %s is blocked: %t", what, session, got)
			}
		}
		if got := d.BlockedBotChats(machine); !slices.Equal(slices.Sorted(slices.Values(got)), refused) {
			t.Errorf("%s: the blocked chats are %v, want %v", what, got, refused)
		}
		if got := len(nodes[machine].sent()) - before; got != sent {
			t.Errorf("%s: the node got %d messages, want %d", what, got, sent)
		}
	}
	want("no rule", "mac")
	block(t, m, "/elsewhere")
	want("another folder blocked", "mac")
	block(t, m, "/bots/helper")
	want("its folder blocked", "mac", "home", "side")
	want("its folder blocked, on another computer", "win")
	if err := d.machineByID("mac").call(context.Background(), "session.start", map[string]any{"resume_session_id": "home"}, nil); !botBlocked(err) {
		t.Errorf("a start that goes on with its chat: %v", err)
	}
	nodes["mac"].list("plain", "second")
	eventually(t, 5*time.Second, "the shorter list", func() bool { return len(m.sessionList()) == 2 })
	want("and listed no more", "mac", "home", "side")
	block(t, m, "/work/site")
	want("the folder of its side chat blocked", "mac", "side")
	for _, c := range []struct {
		machine, session, folder string
		bot                      proto.BotID
		blocked                  bool
	}{{"mac", "of-a-card", "/work/site/x", "", true}, {"mac", "of-a-card", "/work", "", false}, {"nope", "home", "/work/site", "", false}, {"mac", "side", "", "b1", true}, {"mac", "home", "", "b1", false}} {
		if bot, blocked := d.BlockedBotChat(c.machine, c.session, c.folder); bot.ID != c.bot || blocked != c.blocked {
			t.Errorf("%s of %s in %q: %+v %t", c.session, c.machine, c.folder, bot, blocked)
		}
	}
	block(t, m, "")
	want("lifted", "mac")
}

// A call that waits for the node to come back is looked at again before it goes.
func TestARuleSetWhileACallWaitsForItsNode(t *testing.T) {
	d, _ := heldDevices(t, newHeldMem(), time.Hour)
	n, up := botNode(), make(chan struct{})
	close(up)
	m := laterMachine(t, d, "mac", "mac", n, up)
	eventually(t, 5*time.Second, "the list", func() bool { return len(m.sessionList()) == 4 })
	n.mu.Lock()
	n.answer = func(map[string]any) (any, error) {
		block(t, m, "/bots")
		return nil, &rpc.Error{Code: "node_restarting", Message: "not now"}
	}
	n.mu.Unlock()
	if err := callAbout(d, "mac", "session.send", "home"); !botBlocked(err) {
		t.Errorf("answered %v", err)
	}
	if got := n.sent(); len(got) != 1 {
		t.Errorf("sent %v", got)
	}
}

// What waits for a computer that is away stops waiting when the bot it is for is blocked. It is kept, says why, and goes when its
// owner says so once the rule is lifted, never by itself. A message that may have arrived stays one that may have.
func TestHeldMessagesForABlockedBot(t *testing.T) {
	st := newHeldMem()
	d, pub := heldDevices(t, st, 50*time.Millisecond)
	n, up := botNode(), make(chan struct{})
	m := laterMachine(t, d, "mac", "Studio Mac", n, up)
	m.takeRows(n.sessions()) // its last list, from before it went away
	mux, ctx := d.Handler(http.NotFoundHandler()), context.Background()
	hold := func(session, id string) error {
		t.Helper()
		_, err := d.Call(ctx, heldSend("mac", session, id, "text "+id))
		return err
	}
	for _, c := range [][2]string{{"home", "a"}, {"home", "b"}, {"side", "c"}, {"plain", "d"}} {
		heldAnswerOf(t, nil, hold(c[0], c[1]))
	}
	states := func() map[string]string {
		out := map[string]string{}
		for _, op := range st.all() {
			out[op.OpID] = strings.TrimSuffix(op.State+" "+op.Failure, " ")
		}
		return out
	}
	want := func(what, of string) {
		t.Helper()
		var got []string
		for id, state := range states() {
			got = append(got, id+" "+state)
		}
		slices.Sort(got)
		if strings.Join(got, ", ") != of {
			t.Errorf("%s: %v, want %s", what, got, of)
		}
	}
	told := pub.count("mac")
	block(t, m, "/bots/helper")
	want("blocked", "a failed refused, b failed refused, c failed refused, d waiting")
	eventually(t, 2*time.Second, "the rows told again", func() bool { return pub.count("mac") > told })
	line := func(lang i18n.Lang) string { return d.HeldMessages("mac", lang)["home"][0].Error }
	if en, ja := line(i18n.En), line(i18n.Ja); !strings.Contains(en, i18n.T(i18n.En, "rpc-errors.bot_blocked")) || !strings.Contains(ja, i18n.T(i18n.Ja, "rpc-errors.bot_blocked")) {
		t.Errorf("the line under it %q, %q", en, ja)
	}
	if err := hold("home", "e"); !botBlocked(err) {
		t.Errorf("one more: %v", err)
	}
	if err := hold("home", "a"); !botBlocked(err) {
		t.Errorf("the same one again: %v", err)
	}
	if code, body := personCall(t, mux, "POST", "/api/v1/sessions/mac/home/held/a/retry"); code != http.StatusForbidden || body["code"] != proto.CodeBotBlocked {
		t.Errorf("a retry while blocked: %d %v", code, body)
	}
	if found, err := d.HeldRetry(ctx, "home", "a"); !found || !botBlocked(err) {
		t.Errorf("the same from elsewhere: %t %v", found, err)
	}
	if code, body := personCall(t, mux, "DELETE", "/api/v1/sessions/mac/home/held/b"); code != http.StatusOK {
		t.Errorf("deleted while blocked: %d %v", code, body)
	}
	want("asked for again", "a failed refused, c failed refused, d waiting")
	// The manager started again, one from before the bots' chats were kept: no list has had them, and their messages still make rows of them.
	if err := st.PutSetting(ctx, botChatsKey("mac"), botChatBook{}); err != nil {
		t.Fatal(err)
	}
	d2 := newTestDevices(t)
	d2.opts.Store = st
	m2 := offlineMachine(d2, "mac", "Studio Mac")
	if known := d2.BlockedBotChats("mac"); !d2.heldLoad(ctx) || len(known) != 0 {
		t.Errorf("before the messages are read: %v", known)
	}
	if got := slices.Sorted(slices.Values(d2.BlockedBotChats("mac"))); !slices.Equal(got, []string{"home", "side"}) {
		t.Errorf("after a restart the blocked chats are %v", got)
	}
	m2.takeRows([]proto.Session{{SessionID: "home", Cwd: "/elsewhere", Hierarchy: &proto.SessionHierarchy{Bot: &proto.BotRef{ID: "b1", Home: true}}}})
	if got := d2.BlockedBotChats("mac"); !slices.Equal(got, []string{"side"}) {
		t.Errorf("one of them listed in a folder that no rule is about: %v", got)
	}
	close(up)
	eventually(t, 5*time.Second, "the other one sent", func() bool { return slices.Equal(n.sent(), []string{"d"}) && len(states()) == 2 })
	heldTicks(t, d, 3)
	block(t, m, "")
	heldTicks(t, d, 3)
	want("back, and the rule lifted", "a failed refused, c failed refused")
	if code, body := personCall(t, mux, "POST", "/api/v1/sessions/mac/home/held/a/retry"); code != http.StatusOK {
		t.Fatalf("a retry after the lift: %d %v", code, body)
	}
	eventually(t, 5*time.Second, "the one its owner sent", func() bool { return slices.Equal(n.sent(), []string{"d", "a"}) })
	want("sent", "c failed refused")
}

// The evidence of a message that may have arrived is not lost to a rule: nobody says that it did not.
func TestAnUnclearMessageForABlockedBotStaysUnclear(t *testing.T) {
	st := newHeldMem()
	putHeld(t, st, "home", "a", db.HeldWaiting, db.HeldUnclear, time.Now())
	putHeld(t, st, "home", "b", db.HeldFailed, db.HeldUnclear, time.Now())
	d, _ := heldDevices(t, st, time.Hour)
	m := offlineMachine(d, "mac", "Studio Mac")
	m.takeRows(botNode().sessions())
	block(t, m, "/bots")
	for _, op := range st.all() {
		if op.State != db.HeldFailed || op.Failure != db.HeldUnclear || op.Error != "" {
			t.Errorf("%s: %s %s %q", op.OpID, op.State, op.Failure, op.Error)
		}
	}
	if got := d.HeldMessages("mac", i18n.En)["home"]; len(got) != 2 || got[0].Error != "Might not have arrived. Retry checks the chat first." {
		t.Errorf("shown as %+v", got)
	}
}

// Rules that cannot be read block nothing by themselves, and lift nothing either: what the computer said of its bot stands.
func TestRulesThatCannotBeRead(t *testing.T) {
	blocks := func(d *Devices, session string) bool {
		_, blocked := d.BlockedBotChat("mac", session, "")
		return blocked
	}
	d := newTestDevices(t)
	st := newMemStore()
	d.opts.Store = st
	m := offlineMachine(d, "mac", "Studio Mac")
	m.takeRows(botNode().sessions())
	if d.BlocksAgentFolder("mac", "") || d.BlocksAgentFolder("nope", "") {
		t.Error("no rule may block something")
	}
	block(t, m, "/bots")
	if !d.BlocksAgentFolder("mac", "") || !d.BlocksAgentFolder("mac", "/bots/helper") || d.BlocksAgentFolder("mac", "/work/site") || !blocks(d, "home") {
		t.Error("the rule is not gone by")
	}
	d2 := newTestDevices(t) // started again while the store does not answer
	st.mu.Lock()
	st.fail = errors.New("no store")
	st.mu.Unlock()
	d2.opts.Store = st
	m2 := offlineMachine(d2, "mac", "Studio Mac")
	m2.takeRows(botNode().sessions())
	if !d2.BlocksAgentFolder("mac", "") || d2.BlocksAgentFolder("mac", "/bots/helper") || blocks(d2, "home") {
		t.Error("not known is not what is said")
	}
}
