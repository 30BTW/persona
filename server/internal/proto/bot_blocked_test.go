package proto

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Every call about a session is refused for a blocked bot, one that nobody has thought of yet too, but those that let go of
// something.
func TestRefusedForBlockedBot(t *testing.T) {
	for _, method := range []string{"session.items", "session.info", "session.send", "session.queue.replace", "session.queue.send_now", "session.fork",
		"session.start", "session.watch", "session.follow", "terminal.watch", "terminal.input", "session.image", "session.a_call_of_tomorrow"} {
		if !RefusedForBlockedBot(method) {
			t.Errorf("%s is answered", method)
		}
	}
	for _, method := range []string{"session.interrupt", nodeproto.OwnerInterrupt, "session.queue.withdraw", "session.unwatch", "session.unfollow",
		"terminal.unwatch", "session.seen", MethodSessionEchoStatus, "assistant.segment.turn", "agentbot.describe"} {
		if RefusedForBlockedBot(method) {
			t.Errorf("%s is refused", method)
		}
	}
}

func TestSessionsOfCall(t *testing.T) {
	type start struct {
		Session string `json:"session_id,omitempty"`
		Resume  string `json:"resume_session_id,omitempty"`
	}
	for _, c := range []struct {
		params any
		want   []string
	}{
		{json.RawMessage(`{"session_id":"a","text":"hello"}`), []string{"a"}},
		{start{Session: "a", Resume: "b"}, []string{"a", "b"}},
		{map[string]any{"resume_session_id": "b"}, []string{"b"}},
		{start{}, nil}, {nil, nil}, {json.RawMessage(nil), nil}, {json.RawMessage(`{"session_id":7}`), nil}, {json.RawMessage(`[]`), nil},
	} {
		if got := SessionsOfCall(c.params); !slices.Equal(got, c.want) {
			t.Errorf("%v names %v, want %v", c.params, got, c.want)
		}
	}
}

// The refusal says to a client that nothing went and that trying again does not help.
func TestBotBlockedRefusal(t *testing.T) {
	var said struct {
		Delivered string `json:"delivered"`
		Retryable *bool  `json:"retryable"`
	}
	err := BotBlockedRefusal("words")
	if json.Unmarshal(err.Data, &said) != nil || err.Code != "bot_blocked" || err.Message != "words" || said.Delivered != "none" || said.Retryable == nil || *said.Retryable {
		t.Errorf("the refusal %+v %s", err, err.Data)
	}
}
