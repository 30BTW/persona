package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGateAddressMissing(t *testing.T) {
	gates := []proto.CommandGate{
		{Command: "ready", BaseEnv: "READY_BASE", Env: map[string]string{"READY_BASE": "http://127.0.0.1:1"}},
		{Command: "empty", BaseEnv: "EMPTY_BASE", Env: map[string]string{"OTHER": "http://127.0.0.1:1"}},
		{Command: "relayed", BaseEnv: "RELAYED_BASE", Relay: true},
		{Command: "ready", BaseEnv: "LATER_BASE"}, // the first gate of a command is the one asked about
	}
	for command, want := range map[string]bool{"ready": false, "empty": true, "relayed": false, "unknown": false, "": true} {
		if got := GateAddressMissing(gates, command); got != want {
			t.Errorf("%q: %v, want %v", command, got, want)
		}
	}
}

func TestBatchActionCoversOnlyAnOwnersOwnMessage(t *testing.T) {
	g := proto.CommandGate{Command: "ex"}
	send := LarkCall{Method: "POST", Path: "/conversations/c1/messages", Query: "q=1", Body: `{"text":"hi"}`}
	with := func(edit func(c *LarkCall)) LarkCall { c := send; edit(&c); return c }
	dynamic := with(func(c *LarkCall) { c.Body = `{"text":"$MSG"}` })
	for _, tc := range []struct {
		name            string
		call            LarkCall
		waiting, goes   bool
		account, atBody string
	}{
		{"a message", send, true, true, "1", send.Body},
		{"as another account", with(func(c *LarkCall) { c.Account = "2" }), true, true, "2", send.Body},
		{"a body the shell expands", dynamic, false, true, "1", dynamic.Body},
		{"a literal dollar", with(func(c *LarkCall) { c.Body, c.BodyLiteral = dynamic.Body, true }), true, true, "1", dynamic.Body},
		{"a comment put, not posted", with(func(c *LarkCall) { c.Method, c.Path = "PUT", "/documents/d1/comments/c1" }), false, false, "", ""},
		{"not a message", with(func(c *LarkCall) { c.Path = "/notes" }), false, false, "", ""},
	} {
		for sending, want := range map[bool]bool{false: tc.waiting, true: tc.goes} {
			a, ok := BatchAction(g, tc.call, sending)
			if ok != want {
				t.Errorf("%s, sending %v: %v, want %v", tc.name, sending, ok, want)
			}
			if exp := (proto.ExternalAction{Connector: actionbatch.Lark, Command: "ex", Account: tc.account, Method: "POST", Path: tc.call.Path, Query: "q=1", Body: tc.atBody}); ok && a != exp {
				t.Errorf("%s, sending %v: %+v, want %+v", tc.name, sending, a, exp)
			}
		}
	}
}
