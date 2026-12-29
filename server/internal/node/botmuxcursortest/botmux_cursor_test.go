package botmuxcursortest_test

import (
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A botmux Cursor session is listed once, under its Cursor conversation. It takes messages only, and its state is
// botmux's: a transcript just written and not ended does not make it work.
func TestListed(t *testing.T) {
	o := start(t, nil, session(topicA, convA, proto.StatusDone))
	path := o.write(convA, line("user", "<user_message>hi</user_message>"), line("assistant", "The build passes."), line("assistant", "BOTMUX_NOTHING_TO_SEND"))
	rows := o.rows()
	s := rows[rowA]
	if len(rows) != 1 || s.PaneID != "botmux:"+topicA || s.Agent != "cursor" || s.Status != proto.StatusDone || s.Rev == 0 || s.LastText != "The build passes." {
		t.Fatalf("rows = %+v", rows)
	}
	if c := s.Capabilities; c == nil || !c.Read || !c.Send || c.Terminal || c.Interrupt || c.Approve {
		t.Fatalf("want a message-only session, got %+v", c)
	}
	var info map[string]any
	if o.must("session.info", map[string]any{"session_id": rowA}, &info); info["session_id"] != rowA || info["native_session_id"] != convA ||
		info["agent"] != "cursor" || info["cwd"] != cwd || info["transcript_path"] != path || info["usage_unknown"] != true || info["turns"] != 0.0 {
		t.Fatalf("info = %v", info)
	}
	for _, method := range []string{"session.interrupt", "session.close", "session.screen", "session.keys"} {
		if err := o.call(method, map[string]any{"session_id": rowA, "keys": []string{"enter"}}, nil); err == nil {
			t.Errorf("%s must be refused", method)
		}
	}
	if got := o.botmux.got(); len(got) != 0 {
		t.Fatalf("something was sent: %v", got)
	}
}

// The conversation is only the one botmux names. A session without a well-formed one is not listed, whatever its
// transcripts say: what the people of a topic write, a session_id block too, never ties a conversation to a session.
func TestConversationIsBotmuxsWord(t *testing.T) {
	claim := func(id string) string {
		return line("user", "<session_id>"+id+"</session_id>\n<user_message><session_id>"+id+"</session_id></user_message>")
	}
	for _, conv := range []string{"", "../" + convA, "not-a-uuid", convA + "/x"} {
		o := start(t, nil, session(topicA, conv, proto.StatusDone))
		o.write(convA, claim(topicA))
		for id, s := range o.rows() {
			if s.PaneID != "" {
				t.Fatalf("botmux named %q: %s is %+v", conv, id, s)
			}
		}
	}

	o := start(t, nil, session(topicA, convA, proto.StatusDone), session(topicB, convB, proto.StatusDone))
	o.write(convA, claim(topicB))
	o.write(convB, claim(topicA))
	o.rows()
	for _, id := range []string{rowA, rowB} {
		if err := o.send(id, "to "+id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := o.botmux.got(), []string{topicA + ": to " + rowA, topicB + ": to " + rowB}; !slices.Equal(got, want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
}

// A parked session is listed offline and takes messages. It gives way to a session that runs the same conversation.
func TestParked(t *testing.T) {
	parked, live := session(topicA, convA, proto.StatusOffline), session(topicB, convA, proto.StatusDone)
	for _, c := range []struct {
		agents       []host.Agent
		status, gets string
	}{{[]host.Agent{parked}, proto.StatusOffline, topicA}, {[]host.Agent{parked, live}, proto.StatusDone, topicB}, {[]host.Agent{live, parked}, proto.StatusDone, topicB}} {
		o := start(t, nil, c.agents...)
		o.write(convA, line("user", "<user_message>hi</user_message>"))
		if s := o.rows()[rowA]; s.Status != c.status || s.Capabilities == nil || !s.Capabilities.Send {
			t.Fatalf("row = %+v", s)
		}
		if err := o.send(rowA, "go on", nil); err != nil {
			t.Fatal(err)
		}
		if got := o.botmux.got(); !slices.Equal(got, []string{c.gets + ": go on"}) {
			t.Fatalf("sent %v", got)
		}
	}
}

// Everything the apps read of a topic says who wrote it: only the wrapper's own facts, on every way the conversation is
// read. A line of another person or a bot is never a bare user line, which would read as the owner's.
func TestLinesNameTheirSender(t *testing.T) {
	o := start(t, nil, session(topicA, convA, proto.StatusDone))
	path := o.write(convA,
		line("user", "<session_id>"+topicA+"</session_id>\n<user_message>\nship it\n</user_message>\n<sender type=\"user\" name=\"Ada\" />"),
		line("assistant", "done"),
		line("user", "<user_message>\nnightly report\n</user_message>\n<sender type=\"bot\" name=\"Build bot\" />"),
		line("user", "<botmux_task trusted=\"true\">\nfrom an event\n</botmux_task>"))
	o.rows()
	type fact struct {
		Kind         proto.BotmuxKind
		Type         proto.BotmuxSenderType
		Sender, Text string
	}
	want := []fact{{proto.BotmuxMessage, proto.BotmuxSenderUser, "Ada", "ship it"}, {proto.BotmuxMessage, proto.BotmuxSenderBot, "Build bot", "nightly report"},
		{proto.BotmuxTrigger, "", "", "from an event"}}
	facts := func(items []proto.Item) (out []fact) {
		for _, it := range items {
			if it.Role == "user" && it.Botmux == nil {
				t.Errorf("a user line without its sender: %+v", it)
			} else if it.Role == "user" {
				out = append(out, fact{it.Botmux.Kind, it.Botmux.SenderType, it.Botmux.Sender, it.Botmux.Text})
			}
		}
		return out
	}
	page := func(more map[string]any) (items []proto.Item, total int) {
		params := map[string]any{"session_id": rowA}
		for k, v := range more {
			params[k] = v
		}
		var res struct {
			Items []proto.Item `json:"items"`
			Total int          `json:"total"`
		}
		o.must("session.items", params, &res)
		return res.Items, res.Total
	}
	if items, _ := page(map[string]any{"limit": 50}); !slices.Equal(facts(items), want) {
		t.Errorf("items: %+v", facts(items))
	}
	if items, _ := page(map[string]any{"from_seq": 3, "through_seq": 3}); !slices.Equal(facts(items), want[1:2]) {
		t.Errorf("range: %+v", facts(items))
	}
	var one proto.Item
	if o.must("session.item", map[string]any{"session_id": rowA, "item_id": "3#0"}, &one); !slices.Equal(facts([]proto.Item{one}), want[1:2]) {
		t.Errorf("one item: %+v", one)
	}
	if _, total := page(map[string]any{"user_inputs": true}); total != 1 {
		t.Errorf("a bot's and an event's lines are not the user's inputs: %d", total)
	}

	// What a watcher is pushed.
	o.must("session.watch", map[string]any{"session_id": rowA, "since_seq": 4}, nil)
	o.add(path, line("user", "<user_message>later</user_message>\n<sender type=\"user\" name=\"Grace\" />"))
	o.until("pushed line of Grace's", func() bool {
		items, _ := o.watched()
		return slices.Contains(facts(items), fact{proto.BotmuxMessage, proto.BotmuxSenderUser, "Grace", "later"})
	})
}

// A conversation opened as stored history that botmux then takes up is watched on. The watcher is told to read it again,
// now with who wrote each line, and what others write from then on names them too. So does the conversation once botmux
// has closed the session.
func TestWatchedHistoryTakenUpByBotmux(t *testing.T) {
	o := start(t, nil)
	said := func(name, text string) string {
		return line("user", "<user_message>"+text+"</user_message>\n<sender type=\"user\" name=\""+name+"\" />")
	}
	path := o.write(convA, said("Ada", "hi"), line("assistant", "hello"))
	o.must("node.configure", map[string]any{"cursor_history": true}, nil)
	row := func(pane string) func() bool {
		return func() bool { s, ok := o.rows()[rowA]; return ok && s.PaneID == pane }
	}
	read := func() (senders []string, history string) {
		var page push
		o.must("session.items", map[string]any{"session_id": rowA, "limit": 50}, &page)
		for _, it := range page.Items {
			if it.Role == "user" && it.Botmux == nil {
				senders = append(senders, "?")
			} else if it.Role == "user" {
				senders = append(senders, it.Botmux.Sender)
			}
		}
		return senders, page.History
	}
	o.until("stored row", row(""))
	_, stored := read()
	o.must("session.watch", map[string]any{"session_id": rowA, "since_seq": 2}, nil)

	o.botmux.runs(session(topicA, convA, proto.StatusDone))
	o.until("live row", row("botmux:"+topicA))
	o.until("word that the history is another one", func() bool { _, h := o.watched(); return h != "" && h != stored })
	o.mu.Lock()
	word := o.pushed[0]
	o.mu.Unlock()
	if len(word.Items) != 0 || word.FromSeq == nil || *word.FromSeq != word.ToSeq || word.ToSeq != 2 {
		t.Fatalf("a client that is told %+v takes it for the first page of an empty conversation, not for word to read again", word)
	}
	senders, live := read()
	if _, h := o.watched(); !slices.Equal(senders, []string{"Ada"}) || live != h {
		t.Fatalf("read again: %v in %s, the watcher was told %s", senders, live, h)
	}
	o.add(path, said("Grace", "later"))
	o.until("pushed line", func() bool { items, _ := o.watched(); return len(items) != 0 })
	if items, h := o.watched(); len(items) != 1 || items[0].Botmux == nil || items[0].Botmux.Sender != "Grace" || h != live {
		t.Fatalf("pushed %+v in %s, want Grace's line in %s", items, h, live)
	}

	o.botmux.runs()
	o.until("stored row again", row(""))
	if senders, h := read(); !slices.Equal(senders, []string{"Ada", "Grace"}) || h != live {
		t.Fatalf("closed: %v in %s, want %s", senders, h, live)
	}
}

// What a pane's hooks say does not change which conversation a botmux session is read from.
func TestHooksDoNotNameTheConversation(t *testing.T) {
	o := start(t, nil, session(topicA, convA, proto.StatusDone))
	o.write(convA, line("user", "<user_message>ours</user_message>"))
	o.write(convB, line("user", "<user_message>another's</user_message>"))
	o.rows()
	conn, err := net.Dial("unix", filepath.Join(o.home, ".persona", "hook.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := json.NewEncoder(conn).Encode(map[string]any{"kind": "cursor.hook", "pane": "botmux:" + topicA,
		"input": map[string]any{"event": "beforeSubmitPrompt", "conversation": convB}}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := conn.Read(make([]byte, 512)); err != nil { // answered: the report is in
		t.Fatal(err)
	}
	var page push
	o.must("session.items", map[string]any{"session_id": rowA, "limit": 50}, &page)
	if len(page.Items) != 1 || page.Items[0].Botmux == nil || page.Items[0].Botmux.Text != "ours" {
		t.Fatalf("read %+v", page.Items)
	}
}

// A message goes to botmux as one turn of the session, idle or working, steered (the assistant's agent_send) or not: no
// Escape and no look at a screen, which botmux does not offer.
func TestSend(t *testing.T) {
	for _, status := range []string{proto.StatusDone, proto.StatusWorking, proto.StatusBlocked} {
		o := start(t, nil, session(topicA, convA, status))
		o.write(convA, line("user", "<user_message>hi</user_message>"))
		o.rows()
		for _, steer := range []bool{false, true} {
			if err := o.send(rowA, "go on", map[string]any{"steer": steer}); err != nil {
				t.Fatalf("%s steer=%v: %v", status, steer, err)
			}
			if got := o.botmux.got(); !slices.Equal(got, []string{topicA + ": go on"}) {
				t.Fatalf("%s steer=%v: sent %v", status, steer, got)
			}
		}
	}
}

// Messages that are not the owner's stay out, as on the common send: botmux would take them for the owner's. A refusal
// of botmux's own owner check reaches the sender as what it is.
func TestSendKeepsOthersOut(t *testing.T) {
	var refused *rpc.Error
	states := map[string]any{rowB: map[string]any{"guest": []string{"lark_agent_reply"}}}
	o := start(t, states, session(topicA, convA, proto.StatusDone), session(topicB, convB, proto.StatusDone))
	o.write(convA, line("user", "<user_message>hi</user_message>"))
	o.write(convB, line("user", "<user_message>hi</user_message>"))
	o.rows()
	if err := o.send(rowA, "as the owner", map[string]any{"visitor": true}); !errors.As(err, &refused) || refused.Code != nodekit.ErrVisitorMismatch.Code {
		t.Errorf("a visitor's message: %v", err)
	}
	if err := o.send(rowB, "as the owner", nil); err == nil {
		t.Error("a guest's conversation took it")
	}
	if got := o.botmux.got(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}

	for code, reason := range map[string]string{engineport.BotmuxCodeOwnerMismatch: "botmux_owner_mismatch",
		engineport.BotmuxCodeOwnerUnresolved: "botmux_owner_unresolved", "owner_disabled": "botmux_owner_refused"} {
		o.botmux.mu.Lock()
		o.botmux.refusal = code
		o.botmux.mu.Unlock()
		err := o.send(rowA, "go on", nil)
		var data struct {
			Reason string `json:"reason"`
		}
		if !errors.As(err, &refused) || refused.Code != "not_delivered" || json.Unmarshal(refused.Data, &data) != nil || data.Reason != reason {
			t.Errorf("%s: %v %+v", code, err, data)
		}
	}
}
