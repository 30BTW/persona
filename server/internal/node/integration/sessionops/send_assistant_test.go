package sessionops_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// own is what stands in a request for a value the node takes from this computer: the memory's folder, the notes.
const own = "…"

// sentFields fails the test unless the plugin got want and nothing else, whatever the values that are the node's own.
func sentFields(t *testing.T, params string, want map[string]any) {
	t.Helper()
	var have map[string]any
	if err := json.Unmarshal([]byte(params), &have); err != nil {
		t.Fatal(err)
	}
	for field, value := range want {
		if text, _ := have[field].(string); value == own && text != "" {
			have[field] = own
		}
	}
	got, _ := json.Marshal(have)
	if wanted, _ := json.Marshal(want); string(got) != string(wanted) {
		t.Errorf("the plugin was sent\n%s\nwant\n%s", got, wanted)
	}
}

// answersLater is an assistant conversation in a plugin that takes its first message, and answers the later ones with
// answer.
func (n *testNode) answersLater(id string, answer func() (any, error)) (c *pluginConn, conversation string) {
	n.t.Helper()
	first := true
	return n.assistantOn(id, true, func(method string) (any, error) {
		if method == send && !first {
			return answer()
		}
		first = first && method != send
		return map[string]any{"ok": true}, nil
	})
}

// A message to an assistant conversation a plugin runs: what the plugin is sent, once, and what the manager reads for
// each answer, also when it sends the message again.
func TestSendAssistant(t *testing.T) {
	for _, c := range []struct {
		name        string
		says        any
		err         error
		want, again reply
	}{
		{"delivered", map[string]any{"ok": true}, nil, delivered, delivered},
		{"ok false", map[string]any{"ok": false}, nil, delivered, delivered},
		{"queued", map[string]any{"queued": true}, nil, queued, delivered},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`},
			reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme, id := n.answersLater("acme", func() (any, error) { return c.says, c.err })
				before := len(acme.asked(send))
				read(t, n.ask(send, id, message("m-1")), c.want)
				read(t, n.ask(send, id, message("m-1")), c.again)
				asked := acme.asked(send)[before:]
				if len(asked) != 1 {
					t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
				}
				sentFields(t, asked[0], map[string]any{"assistant": true, "client_msg_id": "m-1", "memory_dir": own,
					"mode": proto.ModeBypass, "session_id": id, "text": "hi"})
			})
		})
	}
}

// A plugin that leaves while it takes an assistant conversation's message may have it. The error names the plugin.
func TestSendAssistantGone(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		var acme *pluginConn
		acme, id := n.answersLater("acme", func() (any, error) { return nil, acme.conn.Close() })
		before := len(acme.asked(send))
		have := n.ask(send, id, message("m-1"))
		if !strings.HasPrefix(have.message, "acme: ") || have.code != "" || have.data != `{"delivered":"unknown"}` {
			t.Errorf("the manager read %+v, want that acme may have the message", have)
		}
		if asked := acme.asked(send)[before:]; len(asked) != 1 {
			t.Errorf("the plugin was asked %d times: %v", len(asked), asked)
		}
	})
}

// Antigravity cannot run a turn in the automatic mode here: the same message goes once more, allowed everything, and
// the manager reads the outcome of that one. Another error is not tried again. (The other message sent again, one a busy
// conversation refused with a new opening, is TestBusyRefusalKeepsTheStoredLists.)
func TestSendAssistantAgainWithoutTheAutomaticMode(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		modes []string
		want  reply
	}{
		{"not available", errors.New("auto mode is unavailable"), []string{"auto", proto.ModeBypass},
			reply{result: `{"permission_mode":"bypassPermissions","queued":false,"session_id":"session-a1"}`}},
		{"another error", errBusy, []string{"auto"}, reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				times := 0
				agy, id := n.answersLater("agy", func() (any, error) {
					if times++; times == 1 {
						return nil, c.err
					}
					return map[string]any{"ok": true}, nil
				})
				before := len(agy.asked(send))
				more := message("m-1")
				maps.Copy(more, map[string]any{"session_id": id, "launcher": "agy", "permission_mode": "auto", "permission_mode_explicit": true})
				read(t, n.call("assistant.send", more), c.want)
				var modes []string
				asked := agy.asked(send)[before:]
				for _, params := range asked {
					var p struct{ Mode string }
					_ = json.Unmarshal([]byte(params), &p)
					modes = append(modes, p.Mode)
				}
				if !slices.Equal(modes, c.modes) {
					t.Fatalf("the plugin was asked in the modes %v, want %v", modes, c.modes)
				}
				if len(asked) == 2 && strings.Replace(asked[0], `"mode":"auto"`, `"mode":"`+proto.ModeBypass+`"`, 1) != asked[1] {
					t.Errorf("the message sent again is another one:\n%s\n%s", asked[0], asked[1])
				}
			})
		})
	}
}

// Compacting an assistant conversation is a message to the plugin too. A plugin that only queued it gives the node
// nothing to follow, and its error reaches the manager as it is.
func TestCompactAssistant(t *testing.T) {
	for _, c := range []struct {
		name string
		says any
		err  error
		want reply
	}{
		{"taken", map[string]any{"ok": true}, nil, delivered},
		{"queued", map[string]any{"queued": true}, nil, reply{code: "compaction_queued", message: "Compaction was queued, so its completion could not be tracked."}},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				acme, id := n.answersLater("acme", func() (any, error) { return c.says, c.err })
				if err := acme.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": id, "agent": "acme", "status": proto.StatusIdle, "cwd": "/w"}}}); err != nil {
					t.Fatal(err)
				}
				n.untilRow("the conversation to be idle", id, func(s proto.Session) bool { return s.Status == proto.StatusIdle })
				before := len(acme.asked(send))
				read(t, n.ask("assistant.compact", id, nil), c.want)
				asked := acme.asked(send)[before:]
				if len(asked) != 1 {
					t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
				}
				sentFields(t, asked[0], map[string]any{"assistant": true, "session_id": id, "text": "/compact"})
			})
		})
	}
}

// A Claude session that runs nowhere, on a computer whose engine is a plugin: the plugin takes it over and is sent the
// message there.
func TestSendContinuesInTheEngine(t *testing.T) {
	for _, c := range []struct {
		name string
		more map[string]any
		err  error
		want reply
		sent map[string]any
	}{
		{"delivered", nil, nil, delivered, map[string]any{"client_msg_id": "m-1", "session_id": chat, "text": "hi"}},
		{"with a picture", map[string]any{"images": []proto.Image{{Mime: "image/png", Data: "aW1n"}}}, nil, delivered,
			map[string]any{"client_msg_id": "m-1", "session_id": chat, "text": "hi", "images": []any{map[string]any{"mime": "image/png", "data": "aW1n"}}}},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"delivered":"unknown","retry":true}`},
			map[string]any{"client_msg_id": "m-1", "session_id": chat, "text": "hi"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachMode(t, func(t *testing.T, n *testNode) {
				dir := filepath.Join(filepath.Dir(n.codexHome), ".claude", "projects", "-w-app")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				lines := `{"type":"user","uuid":"u1","timestamp":"2026-11-04T10:00:00Z","cwd":"/w/app","message":{"role":"user","content":"fix the build"}}
{"type":"assistant","uuid":"a1","timestamp":"2026-11-04T10:00:05Z","message":{"role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"done"}]}}
`
				if err := os.WriteFile(filepath.Join(dir, chat+".jsonl"), []byte(lines), 0o600); err != nil {
					t.Fatal(err)
				}
				n.must("engine.use", map[string]any{"engine": proto.EnginePaseo})
				p := takes(proto.EnginePaseo, nil)
				p.caps["start"], p.caps["resume"] = true, true
				p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
					switch method {
					case "session.start":
						return map[string]any{"session": map[string]any{"session_id": chat, "transcript": chat, "agent": "claude", "status": proto.StatusIdle, "cwd": "/w/app"}}, nil
					case send:
						return map[string]any{"ok": true}, c.err
					}
					return map[string]any{"ok": true}, nil
				}
				paseo := n.connect(p)
				more := message("m-1")
				maps.Copy(more, c.more)
				read(t, n.ask(send, chat, more), c.want)
				asked := paseo.asked(send)
				if len(asked) != 1 {
					t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
				}
				sentFields(t, asked[0], c.sent)
			})
		})
	}
}

// A message to an assistant conversation Cursor runs. A standalone node connects its own Cursor bridge, so only a
// resident one can be given this plugin. It is not told the message's id, and its error is not marked as one after which
// the message may have arrived.
func TestSendCursorAssistant(t *testing.T) {
	for _, c := range []struct {
		name string
		says any
		err  error
		want reply
	}{
		{"queued", map[string]any{"ok": true, "queued": true}, nil, reply{result: `{"permission_mode":"plan","queued":true,"session_id":"cursor-1"}`}},
		{"refused", nil, errBusy, reply{code: "busy", message: "not now", data: `{"retry":true}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			drivers := &agentexec.Registry{}
			if err := agentexec.RegisterBuiltins(drivers); err != nil {
				t.Fatal(err)
			}
			n := startNode(t, drivers)
			n.configure()
			dir := filepath.Join(filepath.Dir(n.socket), "assistant")
			p := takes("cursor-acp", nil)
			p.caps["start"] = true
			p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
				if method == "session.start" {
					return map[string]any{"session": map[string]any{"session_id": "cursor-1", "cwd": dir, "status": proto.StatusIdle}}, nil
				}
				return c.says, c.err
			}
			acp := n.connect(p)
			more := message("m-1")
			maps.Copy(more, map[string]any{"launcher": "cursor", "cwd": dir, "permission_mode": proto.ModePlan, "permission_mode_explicit": true})
			read(t, n.call("assistant.send", more), c.want)
			asked := acp.asked(send)
			if len(asked) != 1 {
				t.Fatalf("the plugin was asked %d times: %v", len(asked), asked)
			}
			sentFields(t, asked[0], map[string]any{"assistant_session_id": "cursor-1", "context": own, "permission_mode": proto.ModePlan,
				"session_id": "cursor-1", "text": "hi"})
		})
	}
}
