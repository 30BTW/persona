package sessionops_test

import (
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	send   = "session.send"
	unseen = proto.MethodSessionSendUnseen
)

var (
	delivered = reply{result: `{"ok":true}`}
	queued    = reply{result: `{"ok":true,"queued":true}`}
)

// takes is a plugin that takes messages and answers each with answer; nil accepts it.
func takes(id string, answer func(*pluginConn) (any, error)) plugin {
	return plugin{id: id, caps: map[string]bool{"send": true}, answer: func(c *pluginConn, method string, _ json.RawMessage) (any, error) {
		if answer != nil && (method == send || method == unseen) {
			return answer(c)
		}
		return map[string]any{"ok": true}, nil
	}}
}

// message is a message the manager sends under id.
func message(id string) map[string]any { return map[string]any{"text": "hi", "client_msg_id": id} }

// sent fails the test unless the connection was sent exactly these messages.
func sent(t *testing.T, c *pluginConn, want ...string) {
	t.Helper()
	if have := c.asked(send); !slices.Equal(have, want) {
		t.Errorf("%s was sent\n%s\nwant\n%s", c.id, strings.Join(have, "\n"), strings.Join(want, "\n"))
	}
}

func read(t *testing.T, have, want reply) {
	t.Helper()
	if have != want {
		t.Errorf("the manager read %+v, want %+v", have, want)
	}
}

// What the manager reads for each answer of a plugin, and reads again when it sends the same message again: a message
// that arrived, or may have, is not put to the plugin twice, one the plugin said it did not take is.
func TestSendPluginAnswers(t *testing.T) {
	for _, c := range []struct {
		name  string
		says  any
		err   error
		want  reply
		again int // how often the plugin is asked once the manager sent the message twice
	}{
		{name: "delivered", says: map[string]any{"ok": true}, want: delivered, again: 1},
		{name: "queued", says: map[string]any{"ok": true, "queued": true}, want: queued, again: 1},
		{name: "queued, without ok", says: map[string]any{"queued": true}, want: queued, again: 1},
		{name: "queued, not as a boolean", says: map[string]any{"queued": "true"}, want: delivered, again: 1},
		{name: "ok false", says: map[string]any{"ok": false}, want: delivered, again: 1},
		{name: "no object", says: "fine", want: delivered, again: 1},
		{name: "refused", err: errBusy, want: reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`}, again: 1},
		{name: "refused, nothing sent", err: &rpc.Error{Code: "busy", Message: "not now", Data: json.RawMessage(`{"delivered":"none","retry":true}`)},
			want: reply{code: "busy", message: "not now", data: `{"delivered":"none","retry":true}`}, again: 2},
		{name: "failed without a code", err: &rpc.Error{Message: "boom"}, want: reply{message: "boom", data: `{"delivered":"unknown"}`}, again: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme := n.connect(takes("acme", func(*pluginConn) (any, error) { return c.says, c.err }))
				acme.list(chat)
				read(t, n.ask(send, chat, message("m-1")), c.want)
				second := n.ask(send, chat, message("m-1"))
				if c.want == queued { // a repeat does not say again that the first one was queued
					read(t, second, delivered)
				} else {
					read(t, second, c.want)
				}
				if asked := acme.asked(send); len(asked) != c.again {
					t.Errorf("the plugin was asked %d times, want %d: %v", len(asked), c.again, asked)
				}
				var reports []string
				if c.want == queued {
					reports = []string{`{"session_id":"` + chat + `","client_msg_id":"m-1","queued":true}`}
				}
				n.until("the report of the queued message", func() bool { return len(n.events("session.turn")) >= len(reports) })
				if have := n.events("session.turn"); !slices.Equal(have, reports) {
					t.Errorf("the manager was told %v, want %v", have, reports)
				}
			})
		})
	}
}

// A message without an id is not remembered: the plugin's own error reaches the manager as it is, and a repeat is sent.
func TestSendPluginErrorWithoutAnID(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme := n.connect(takes("acme", func(*pluginConn) (any, error) { return nil, errBusy }))
		acme.list(chat)
		for range 2 {
			read(t, n.ask(send, chat, map[string]any{"text": "hi"}), reply{code: "busy", message: "not now", data: `{"retry":true}`})
		}
		plain := `{"client_msg_id":"","session_id":"` + chat + `","text":"hi"}`
		sent(t, acme, plain, plain)
	})
}

// A plugin that leaves while it takes a message may have it: the manager reads that, and the message is not sent again,
// neither while the plugin is away nor once it is back.
func TestSendPluginGone(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		p := takes("acme", func(c *pluginConn) (any, error) { return nil, c.conn.Close() })
		acme := n.connect(p)
		acme.list(chat)
		var may []reply
		for _, why := range []string{rpc.ErrDropped.Error(), io.EOF.Error()} {
			may = append(may, reply{message: "acme: " + why, data: `{"delivered":"unknown"}`})
		}
		first := n.ask(send, chat, message("m-1"))
		read(t, first, oneOf(first, may))
		n.untilRow("the plugin's session to leave the list", chat, func(s proto.Session) bool { return s.SessionID == "" })
		read(t, n.ask(send, chat, message("m-1")), away("acme"))

		back := n.connect(takes("acme", nil))
		back.list(chat)
		read(t, n.ask(send, chat, message("m-1")), first)
		sent(t, back)
		read(t, n.ask(send, chat, message("m-2")), delivered)
	})
}

// A plugin that does not answer in the node's time may have the message too. The node waits half a minute.
func TestSendPluginTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the node's own limit")
	}
	n := startNode(t, nil)
	n.configure()
	over := make(chan struct{})
	acme := n.connect(takes("acme", func(*pluginConn) (any, error) { <-over; return nil, errBusy }))
	defer close(over)
	acme.list(chat)
	late := reply{message: "acme: context deadline exceeded", data: `{"delivered":"unknown"}`}
	read(t, n.callWithin(time.Minute, send, map[string]any{"session_id": chat, "text": "hi", "client_msg_id": "m-1"}), late)
	read(t, n.ask(send, chat, message("m-1")), late)
	if asked := acme.asked(send); len(asked) != 1 {
		t.Errorf("the plugin was asked %d times", len(asked))
	}
}

// The same message sent several times at once goes to the plugin once, and each sender reads that one's outcome.
func TestSendPluginAtOnce(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		asked, over := make(chan struct{}, 8), make(chan struct{})
		acme := n.connect(takes("acme", func(*pluginConn) (any, error) { asked <- struct{}{}; <-over; return nil, errBusy }))
		acme.list(chat)
		replies := make(chan reply, 4)
		for range cap(replies) {
			go func() { replies <- n.ask(send, chat, message("m-1")) }()
		}
		<-asked
		close(over)
		for range cap(replies) {
			read(t, <-replies, reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`})
		}
		if len(acme.asked(send)) != 1 {
			t.Errorf("the plugin was asked %v", acme.asked(send))
		}
	})
}

// A repeat the manager makes only when the message was not seen. The node knows nothing of the first one: refused. The
// plugin showed it: answered at once. Neither asks the plugin. (The third outcome, sent again under this name, needs a
// transcript of the node's own: TestRuntimeHandleSendUnseen.)
func TestSendUnseenPlugin(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme := n.connect(takes("acme", nil))
		acme.list(chat)
		unconfirmed := reply{code: proto.CodeEchoUnconfirmed, message: "the node could not confirm that the held message was unseen"}
		read(t, n.ask(unseen, chat, message("m-1")), unconfirmed)
		read(t, n.ask(send, chat, message("m-1")), delivered)
		read(t, n.ask(unseen, chat, message("m-1")), unconfirmed)

		n.must("session.watch", map[string]any{"session_id": chat})
		if err := acme.peer.Notify("session.items", map[string]any{"session_id": chat, "items": []proto.Item{
			{ID: "u-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi", TS: time.Now()}}}); err != nil {
			t.Fatal(err)
		}
		n.until("the message to be seen", func() bool { // the event sent before that names no line
			return slices.ContainsFunc(n.events("session.echo"), func(e string) bool { return strings.Contains(e, `"line":"`) })
		})
		read(t, n.ask(unseen, chat, message("m-1")), delivered)
		if again := acme.asked(unseen); len(again) != 0 {
			t.Errorf("the plugin was asked %v", again)
		}
	})
}

// A message refused before the plugin is asked, by what the plugin or the session is.
func TestSendPluginRefused(t *testing.T) {
	saved := map[string]any{
		"guest-1": map[string]any{"guest": []string{"kb_search"}, "guest_kind": "guest", "cwd": "/w"},
		"inbox-1": map[string]any{"origin": "inbox", "origin_known": true, "cwd": "/w"},
	}
	for _, c := range []struct {
		name, id string
		can      bool
		want     reply
	}{
		{"not declared", chat, false, reply{code: "unsupported", message: "unsupported: acme 的会话不支持从手机发消息"}},
		{"a guest's session", "guest-1", true, reply{code: proto.CodeLauncherIncompatible, data: `{"delivered":"none","reason":"guest_direct_runtime_send_forbidden","retryable":false}`}},
		{"an Inbox session", "inbox-1", true, reply{code: proto.CodeLauncherIncompatible, data: `{"delivered":"none","reason":"inbox_direct_runtime_send_forbidden","retryable":false}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachModeWith(t, saved, func(t *testing.T, n *testNode) {
				p := takes("acme", nil)
				p.caps["send"] = c.can
				acme := n.connect(p)
				acme.list(c.id)
				have := n.ask(send, c.id, message("m-1"))
				if c.want.message == "" {
					have.message = ""
				}
				read(t, have, c.want)
				sent(t, acme)
			})
		})
	}
}

// What a plugin is sent, to the byte: each field when it is said, and none that was not.
func TestSendPluginFields(t *testing.T) {
	const agy = "agy-11111111-2222-4333-8444-555555555555"
	for _, c := range []struct {
		name, plugin, id string
		caps             []string
		more             map[string]any
		want             string
	}{
		{"a message", "acme", chat, nil, nil, `{"client_msg_id":"m-1","session_id":"` + chat + `","text":"hi"}`},
		{"with no pictures", "acme", chat, nil, map[string]any{"images": []proto.Image{}}, `{"client_msg_id":"m-1","session_id":"` + chat + `","text":"hi"}`},
		{"with a picture", "acme", chat, nil, map[string]any{"images": []proto.Image{{Mime: "image/png", Data: "aW1n"}}},
			`{"client_msg_id":"m-1","images":[{"mime":"image/png","data":"aW1n"}],"session_id":"` + chat + `","text":"hi"}`},
		{"with a mode, and a model it cannot take", "acme", chat, []string{"model"}, map[string]any{"permission_mode": "plan", "model": "m"},
			`{"client_msg_id":"m-1","mode":"plan","session_id":"` + chat + `","text":"hi"}`},
		{"with a mode and a model", "agy", agy, []string{"model"}, map[string]any{"permission_mode": "plan", "model": "m"},
			`{"client_msg_id":"m-1","mode":"plan","model":"m","session_id":"` + agy + `","text":"hi"}`},
		{"that wakes another session", "acme", chat, nil, map[string]any{"a2a_wake_on_send": true},
			`{"a2a_wake_on_send":true,"client_msg_id":"m-1","session_id":"` + chat + `","text":"hi"}`},
		{"that joins the turn", "acme", chat, []string{"steer"}, map[string]any{"steer": true},
			`{"client_msg_id":"m-1","session_id":"` + chat + `","steer":true,"text":"hi"}`},
		{"of a segment", "acme", chat, nil, map[string]any{"client_msg_id": "segment-once:1"}, `{"session_id":"` + chat + `","text":"hi"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				p := takes(c.plugin, nil)
				for _, can := range c.caps {
					p.caps[can] = true
				}
				conn := n.connect(p)
				conn.list(c.id)
				more := message("m-1")
				maps.Copy(more, c.more)
				read(t, n.ask(send, c.id, more), delivered)
				sent(t, conn, c.want)
			})
		})
	}
}

// waiting sends a message that has to wait for the one the plugin c is taking, and returns once the node took it in. A
// read of the session that the plugin holds back is shared by the reads after it until the node takes a message in: the
// first read that asks the plugin again came after that.
func (n *testNode) waiting(c *pluginConn, id string, more map[string]any) <-chan reply {
	n.t.Helper()
	const items = "session.items"
	hold := make(chan struct{})
	c.mu.Lock()
	c.holds = map[string]chan struct{}{items: hold}
	before := len(c.got[items])
	c.mu.Unlock()
	held := make(chan reply, 1)
	go func() { held <- n.ask(items, id, nil) }()
	n.until("the read the plugin holds back", func() bool { return len(c.asked(items)) == before+1 })
	replied := make(chan reply, 1)
	go func() { replied <- n.ask(send, id, more) }()
	n.until("the message to be taken in", func() bool {
		n.callWithin(20*time.Millisecond, items, map[string]any{"session_id": id})
		return len(c.asked(items)) > before+1
	})
	close(hold)
	<-held
	return replied
}

// A message waits for the one before it. The session is closed meanwhile: it is not sent.
func TestSendPluginClosedWhileWaiting(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		asked, over := make(chan struct{}, 2), make(chan struct{})
		p := takes("acme", func(*pluginConn) (any, error) { asked <- struct{}{}; <-over; return map[string]any{"ok": true}, nil })
		p.caps["close"] = true
		acme := n.connect(p)
		acme.list(chat)
		first := make(chan reply, 1)
		go func() { first <- n.ask(send, chat, message("m-1")) }()
		<-asked
		second := n.waiting(acme, chat, message("m-2"))
		read(t, n.ask("session.close", chat, nil), delivered)
		close(over)
		read(t, <-first, delivered)
		read(t, <-second, notSent("cancelled", "session was closed before send"))
		sent(t, acme, `{"client_msg_id":"m-1","session_id":"`+chat+`","text":"hi"}`)
	})
}

// readonlyIn starts a session in the plugin that must not write, and lists it as running.
func (n *testNode) readonlyIn(c *pluginConn, id string) {
	n.t.Helper()
	n.must("session.start", map[string]any{"session_id": id, "cwd": n.t.TempDir(), "launcher": c.id, "permission_mode": proto.ModePlan, "enforce_readonly": true})
	c.list(id)
}

// guarded is a plugin that keeps a session from writing, and can have its turn interrupted.
func guarded(answer func(*pluginConn) (any, error)) plugin {
	p := takes("acme", nil)
	for _, can := range []string{"start", "modes", "enforce_readonly", "interrupt", "close"} {
		p.caps[can] = true
	}
	p.answer = func(c *pluginConn, method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			var asked struct {
				SessionID string `json:"session_id"`
				Cwd       string `json:"cwd"`
			}
			err := json.Unmarshal(params, &asked)
			return map[string]any{"session": map[string]any{"session_id": asked.SessionID, "cwd": asked.Cwd, "status": proto.StatusIdle}}, err
		case interrupt:
			return answer(c)
		}
		return map[string]any{"ok": true}, nil
	}
	return p
}

// A session that must not write: every message says so, in the mode that allows nothing more, and one that asks for
// another mode is refused.
func TestSendPluginReadonly(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme := n.connect(guarded(nil))
		n.readonlyIn(acme, "locked-1")
		read(t, n.ask(send, "locked-1", message("m-1")), delivered)
		more := message("m-2")
		more["permission_mode"] = proto.ModeBypass
		if have := n.ask(send, "locked-1", more); have.code != proto.CodeModesUnsupported {
			t.Errorf("the manager read %+v, want %s", have, proto.CodeModesUnsupported)
		}
		sent(t, acme, `{"client_msg_id":"m-1","enforce_readonly":true,"mode":"default","session_id":"locked-1","text":"hi"}`)
	})
}

// The node looks once more right before a message goes out. This one first breaks into the turn; while the plugin ends
// that turn, the plugin stops promising to keep the session from writing, or the session is closed.
func TestSendPluginIsCheckedAgainBeforeItIsSent(t *testing.T) {
	for _, c := range []struct {
		name string
		id   string
		then func(*testNode, *pluginConn)
		want reply
	}{
		{"no longer read-only", "locked-1", func(_ *testNode, c *pluginConn) {
			p := guarded(nil)
			delete(p.caps, "enforce_readonly")
			c.hello(p)
		}, reply{code: "readonly_unsupported"}},
		{"closed", chat, func(n *testNode, _ *pluginConn) { n.must("session.close", map[string]any{"session_id": chat}) },
			reply{code: "cancelled"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				stopping, over := make(chan struct{}, 1), make(chan struct{})
				acme := n.connect(guarded(func(*pluginConn) (any, error) {
					stopping <- struct{}{}
					<-over
					return map[string]any{"ok": true, "settled": true}, nil
				}))
				if c.id == chat {
					acme.list(chat)
				} else {
					n.readonlyIn(acme, c.id)
				}
				more := message("m-1")
				more["steer"] = true
				replied := make(chan reply, 1)
				go func() { replied <- n.ask(send, c.id, more) }()
				<-stopping
				c.then(n, acme)
				close(over)
				have := <-replied
				if !strings.Contains(have.data, `"delivered":"none"`) {
					t.Errorf("the manager read %+v, want that nothing was sent", have)
				}
				read(t, reply{code: have.code}, c.want)
				sent(t, acme)
			})
		})
	}
}

// Antigravity compacts a full conversation before it takes the message: the message then says that the conversation has
// to be idle, and which compaction it follows. One that is not full is not compacted, and says the first alone.
func TestSendAgyAfterCompaction(t *testing.T) {
	const id = "agy-22222222-3333-4444-5555-666666666666"
	for _, full := range []bool{false, true} {
		t.Run(map[bool]string{false: "not full", true: "full"}[full], func(t *testing.T) {
			eachModeWith(t, map[string]any{id: map[string]any{"launcher": "agy", "cwd": "/w"}}, func(t *testing.T, n *testNode) {
				agy := n.connect(takes("agy", nil))
				row := proto.Session{SessionID: id, Cwd: "/w", Status: proto.StatusIdle, Rev: 1, UpdatedAt: time.Now().UTC(), ContextTokens: 10, ContextWindow: 100000,
					Capabilities: &proto.SessionCapabilities{Send: true, IdleCompactIfFull: true}}
				if full {
					row.ContextTokens = 90000
				}
				if err := agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{row}}); err != nil {
					t.Fatal(err)
				}
				n.untilRow("the idle conversation", id, func(s proto.Session) bool {
					return s.Status == proto.StatusIdle && s.ContextTokens == row.ContextTokens
				})
				more := message("m-1")
				more["compact_if_full"], more["require_idle_compact"] = true, true
				replied := make(chan reply, 1)
				go func() { replied <- n.ask(send, id, more) }()
				if !full {
					read(t, <-replied, delivered)
					sent(t, agy, `{"client_msg_id":"m-1","require_idle":true,"session_id":"`+id+`","text":"hi"}`)
					return
				}
				n.until("the compaction", func() bool { return len(agy.asked(send)) == 1 })
				var compact struct {
					Text       string `json:"text"`
					Generation string `json:"compaction_generation"`
				}
				first := agy.asked(send)[0]
				if err := json.Unmarshal([]byte(first), &compact); err != nil || compact.Text != "/compact" || compact.Generation == "" {
					t.Fatalf("the plugin was asked to compact with %s", first)
				}
				if err := agy.peer.Notify("session.compaction.settled", map[string]any{"session_id": id, "generation": compact.Generation, "checkpoint": true}); err != nil {
					t.Fatal(err)
				}
				read(t, <-replied, reply{result: `{"compacted":true,"ok":true}`})
				sent(t, agy, first, `{"client_msg_id":"m-1","require_compaction_generation":"`+compact.Generation+`","require_idle":true,"session_id":"`+id+`","text":"hi"}`)
			})
		})
	}
}
