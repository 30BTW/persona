package sourcechat

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/connector"
)

type memStore struct {
	state map[string]json.RawMessage
	err   error
}

func newMemStore() *memStore { return &memStore{state: map[string]json.RawMessage{}} }

func (m *memStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	raw, ok := m.state[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memStore) put(t *testing.T, state channelsState) {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	m.state[ChannelsStateKey] = raw
}

func runTarget(chat, machine, session string, ext map[string]string, replyTo string, folded ...channelFolded) channelRun {
	if ext == nil {
		ext = map[string]string{}
	}
	return channelRun{Channel: sourceChannel, ReplyTo: replyTo, MachineID: machine, SessionID: session,
		Ext: ext, Folded: folded}
}

func check(t *testing.T, g Guard, ctx context.Context, machine, session, tool, args string) Result {
	t.Helper()
	return g.Check(ctx, machine, session, tool, json.RawMessage(args))
}

func mustBlock(t *testing.T, g Guard, ctx context.Context, machine, session, tool, args string) Result {
	t.Helper()
	got := check(t, g, ctx, machine, session, tool, args)
	if !got.Blocked() {
		t.Fatalf("%s %s must be blocked (machine=%q session=%q)", tool, args, machine, session)
	}
	if !strings.Contains(got.Text(), "image") && !strings.Contains(got.Text(), "只传") {
		t.Fatalf("refusal must describe media-only practice: %q", got.Text())
	}
	return got
}

func mustAllow(t *testing.T, g Guard, ctx context.Context, machine, session, tool, args string) Result {
	t.Helper()
	got := check(t, g, ctx, machine, session, tool, args)
	if got.Blocked() {
		t.Fatalf("%s %s must pass (machine=%q session=%q): %q", tool, args, machine, session, got.Text())
	}
	return got
}

func TestActiveRunDirectBlocksTextAndMediaBackfill(t *testing.T) {
	st := newMemStore()
	st.put(t, channelsState{Runs: []channelRun{runTarget("chat-1", "box", "sess-1",
		map[string]string{"chat_id": "chat-1", "chat_kind": "direct"}, "msg-1")}})
	peer := func(_ context.Context, chatID string) (string, bool, error) {
		if chatID == "chat-1" {
			return "peer-1", true, nil
		}
		return "", false, nil
	}
	g := NewGuard(st, peer)
	ctx := context.Background()

	mustBlock(t, g, ctx, "box", "sess-1", ToolSend, `{"chat":"chat-1","text":"hello"}`)
	mustBlock(t, g, ctx, "box", "sess-1", ToolSend, `{"chat":"chat-1","text":"hello","reply_to":"msg-other"}`)
	mustBlock(t, g, ctx, "box", "sess-1", ToolSendDM, `{"user":"peer-1","text":"hello"}`)
	mustBlock(t, g, ctx, "box", "sess-1", "persona_tool_call", `{"name":"larkx_send","arguments":{"chat":"chat-1","text":"hello"}}`)
	mustBlock(t, g, ctx, "box", "sess-1", "mcp__larkx__larkx_send", `{"chat":"chat-1","text":"hello"}`)
	mustBlock(t, g, ctx, "box", "sess-1", "mcp_larkx_larkx_send_dm", `{"user":"peer-1","text":"hello"}`)
	mustAllow(t, g, ctx, "box", "sess-1", ToolSendDM, `{"user":"peer-2","text":"hello"}`)
	mustAllow(t, g, ctx, "box", "sess-1", ToolSend, `{"chat":"chat-other","text":"hello"}`)

	for _, tc := range []struct {
		name, tool, args string
	}{
		{"image only", ToolSend, `{"chat":"chat-1","image":"/tmp/a.png"}`},
		{"file only", ToolSend, `{"chat":"chat-1","file":"/tmp/a.zip"}`},
		{"blank text", ToolSend, `{"chat":"chat-1","text":" \n\t","image":"/tmp/a.png"}`},
		{"ideographic blank", ToolSend, `{"chat":"chat-1","text":"　","file":"/tmp/a.zip"}`},
		{"folded envelope", "persona_tool_call", `{"name":"larkx_send","arguments":{"chat":"chat-1","file":"/tmp/a.zip"}}`},
		{"legacy fold alias", "persona_call", `{"name":"larkx_send","arguments":{"chat":"chat-1","image":"/tmp/a.png"}}`},
		{"mcp name", "mcp__larkx__larkx_send", `{"chat":"chat-1","image":"/tmp/a.png"}`},
		{"flattened mcp name", "mcp_larkx_larkx_send", `{"chat":"chat-1","file":"/tmp/a.zip"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := json.RawMessage(tc.args)
			got := g.Check(ctx, "box", "sess-1", tc.tool, args)
			if got.Blocked() {
				t.Fatalf("media-only must pass: %q", got.Text())
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(got.Args(), &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields["reply_to"]) != `"msg-1"` {
				t.Fatalf("reply_to not backfilled from active run: %s", got.Args())
			}
			if strings.Contains(string(args), "reply_to") {
				t.Fatalf("input must not be mutated: %s", args)
			}
		})
	}
	explicit := json.RawMessage(`{"chat":"chat-1","file":"/tmp/a.zip","reply_to":"msg-explicit"}`)
	got := g.Check(ctx, "box", "sess-1", ToolSend, explicit)
	if got.Blocked() || string(got.Args()) != string(explicit) {
		t.Fatalf("explicit reply_to must be preserved: blocked=%v args=%s", got.Blocked(), got.Args())
	}
	if got := g.Check(ctx, "box", "sess-1", ToolSendDM, json.RawMessage(`{"user":"peer-1","image":"/tmp/a.png"}`)); got.Blocked() {
		t.Fatalf("media-only DM must pass: %q", got.Text())
	}
}

func TestGroupTopicReplyToSemantics(t *testing.T) {
	st := newMemStore()
	st.put(t, channelsState{Runs: []channelRun{
		runTarget("group-1", "box", "sess-g",
			map[string]string{"chat_id": "group-1", "chat_kind": "group", "topic_id": "root-1"}, "msg-1",
			channelFolded{ReplyTo: "msg-0"}),
		runTarget("topic-1", "box", "sess-g",
			map[string]string{"chat_id": "topic-1", "chat_kind": "topic", "topic_id": "root-2"}, "msg-2"),
	}})
	g := NewGuard(st, nil)
	ctx := context.Background()

	for _, args := range []string{
		`{"chat":"group-1","text":"hello"}`,
		`{"chat":"group-1","text":"hello","reply_to":"msg-1"}`,
		`{"chat":"group-1","text":"hello","reply_to":"msg-0"}`,
		`{"chat":"group-1","text":"hello","reply_to":"root-1"}`,
	} {
		mustBlock(t, g, ctx, "box", "sess-g", ToolSend, args)
	}
	mustAllow(t, g, ctx, "box", "sess-g", ToolSend, `{"chat":"group-1","text":"hello","reply_to":"msg-other"}`)
	mustBlock(t, g, ctx, "box", "sess-g", ToolSend, `{"chat":"topic-1","text":"hello"}`)
	mustBlock(t, g, ctx, "box", "sess-g", ToolSend, `{"chat":"topic-1","text":"hello","reply_to":"root-2"}`)
	mustAllow(t, g, ctx, "box", "sess-g", ToolSend, `{"chat":"topic-1","text":"hello","reply_to":"msg-other"}`)
	got := mustAllow(t, g, ctx, "box", "sess-g", ToolSend, `{"chat":"group-1","image":"/tmp/a.png"}`)
	if !strings.Contains(string(got.Args()), `"reply_to":"msg-1"`) {
		t.Fatalf("group media must backfill run reply_to: %s", got.Args())
	}
	got = mustAllow(t, g, ctx, "box", "sess-g", ToolSend, `{"chat":"group-1","file":"/tmp/a.zip","reply_to":"msg-other"}`)
	if !strings.Contains(string(got.Args()), `"reply_to":"msg-other"`) {
		t.Fatalf("explicit cross-topic media reply_to must be preserved: %s", got.Args())
	}

	// Unknown/missing chat_kind fails safe as a direct chat: reply_to never exempts it.
	st2 := newMemStore()
	st2.put(t, channelsState{Runs: []channelRun{
		runTarget("chat-unknown", "box", "sess-u", map[string]string{"chat_id": "chat-unknown"}, "msg-9"),
	}})
	g2 := NewGuard(st2, nil)
	mustBlock(t, g2, ctx, "box", "sess-u", ToolSend, `{"chat":"chat-unknown","text":"hello","reply_to":"msg-other"}`)
	mustBlock(t, g2, ctx, "box", "sess-u", ToolSend, `{"chat":"chat-unknown","text":"hello","reply_to":"msg-9"}`)
}

func TestHistoricalAnchorsAndInactiveRunsDoNotBlock(t *testing.T) {
	st := newMemStore()
	anchor := channelAnchor{Contribution: sourceChannel, ChatID: "chat-old", ReplyTo: "msg-old", Sequence: 3,
		Previous: []channelAnchor{{Contribution: sourceChannel, ChatID: "chat-older", ReplyTo: "msg-older", Sequence: 1}},
		Shared:   true,
	}
	st.put(t, channelsState{
		ChannelAnchor: map[string]channelAnchor{"box/sess-h": anchor},
		Runs: []channelRun{
			func() channelRun {
				r := runTarget("chat-old", "box", "sess-h", map[string]string{"chat_id": "chat-old", "chat_kind": "direct"}, "msg-old")
				r.Recalled = true
				return r
			}(),
			func() channelRun {
				r := runTarget("chat-old", "box", "sess-h", map[string]string{"chat_id": "chat-old", "chat_kind": "direct"}, "msg-old")
				r.ReceiptPending = true
				return r
			}(),
			runTarget("chat-old", "other-box", "sess-h", map[string]string{"chat_id": "chat-old", "chat_kind": "direct"}, "msg-old"),
			runTarget("chat-old", "box", "sess-other", map[string]string{"chat_id": "chat-old", "chat_kind": "direct"}, "msg-old"),
			{Channel: "feishu", MachineID: "box", SessionID: "sess-h", ReplyTo: "msg-old", Ext: map[string]string{"chat_id": "chat-old"}},
		},
	})
	g := NewGuard(st, func(context.Context, string) (string, bool, error) { return "peer-old", true, nil })
	ctx := context.Background()

	// Historical anchors (latest and shared previous) and non-larkx/inactive runs never block.
	for _, args := range []string{
		`{"chat":"chat-old","text":"hello"}`,
		`{"chat":"chat-older","text":"hello"}`,
	} {
		mustAllow(t, g, ctx, "box", "sess-h", ToolSend, args)
	}
	mustAllow(t, g, ctx, "box", "sess-h", ToolSendDM, `{"user":"peer-old","text":"hello"}`)

	// An active run blocks; ending it (state no longer carries it) immediately lifts the block.
	st.put(t, channelsState{Runs: []channelRun{runTarget("chat-old", "box", "sess-h",
		map[string]string{"chat_id": "chat-old", "chat_kind": "direct"}, "msg-old")}})
	mustBlock(t, g, ctx, "box", "sess-h", ToolSend, `{"chat":"chat-old","text":"hello"}`)
	st.put(t, channelsState{Runs: []channelRun{}})
	mustAllow(t, g, ctx, "box", "sess-h", ToolSend, `{"chat":"chat-old","text":"hello"}`)
}

func TestHeldRunStaysActiveAndEndLiftsBlock(t *testing.T) {
	st := newMemStore()
	held := runTarget("chat-1", "box", "sess-held", map[string]string{"chat_id": "chat-1", "chat_kind": "direct"}, "msg-1")
	held.Held = true
	st.put(t, channelsState{Runs: []channelRun{held}})
	g := NewGuard(st, nil)
	ctx := context.Background()
	mustBlock(t, g, ctx, "box", "sess-held", ToolSend, `{"chat":"chat-1","text":"continuation"}`)
	st.put(t, channelsState{Runs: []channelRun{}})
	mustAllow(t, g, ctx, "box", "sess-held", ToolSend, `{"chat":"chat-1","text":"continuation"}`)
}

func TestLegacyRunChatIDFallsBackOnlyForItsReplyTo(t *testing.T) {
	st := newMemStore()
	st.put(t, channelsState{
		ChannelAnchor: map[string]channelAnchor{"box/sess-legacy": {
			Contribution: sourceChannel, ChatID: "chat-new", ReplyTo: "msg-2", Sequence: 2,
			Previous: []channelAnchor{{Contribution: sourceChannel, ChatID: "chat-dead", ReplyTo: "msg-1", Sequence: 1}},
		}},
		Runs: []channelRun{{Channel: sourceChannel, ReplyTo: "msg-2", MachineID: "box", SessionID: "sess-legacy"}},
	})
	g := NewGuard(st, nil)
	ctx := context.Background()
	mustBlock(t, g, ctx, "box", "sess-legacy", ToolSend, `{"chat":"chat-new","text":"hello"}`)
	mustAllow(t, g, ctx, "box", "sess-legacy", ToolSend, `{"chat":"chat-dead","text":"hello"}`)

	// A historical anchor for another reply_to must never resolve the legacy run.
	st.put(t, channelsState{
		ChannelAnchor: map[string]channelAnchor{"box/sess-legacy": {
			Contribution: sourceChannel, ChatID: "chat-dead", ReplyTo: "msg-1", Sequence: 1,
		}},
		Runs: []channelRun{{Channel: sourceChannel, ReplyTo: "msg-2", MachineID: "box", SessionID: "sess-legacy"}},
	})
	mustAllow(t, g, ctx, "box", "sess-legacy", ToolSend, `{"chat":"chat-dead","text":"hello"}`)
}

func guestCtx() context.Context {
	return connector.WithSpaceToolCallScope(context.Background(), true, "", true, true, "sess-guest", connector.SpaceBinding{})
}

func TestGuestFailClosedAllStatesAndHistoricalAnchors(t *testing.T) {
	st := newMemStore()
	st.put(t, channelsState{
		ChannelAnchor: map[string]channelAnchor{"box/sess-guest": {
			Contribution: sourceChannel, ChatID: "chat-hist", ReplyTo: "msg-hist", Sequence: 3,
			Previous: []channelAnchor{{Contribution: sourceChannel, ChatID: "chat-prev", ReplyTo: "msg-prev", Sequence: 1}},
		}},
		Runs: []channelRun{
			runTarget("chat-active", "box", "sess-guest", map[string]string{"chat_id": "chat-active", "chat_kind": "group", "topic_id": "root-1"}, "msg-active"),
			func() channelRun {
				r := runTarget("chat-recalled", "box", "sess-guest", map[string]string{"chat_id": "chat-recalled", "chat_kind": "direct"}, "msg-r")
				r.Recalled = true
				return r
			}(),
		},
	})
	peer := func(_ context.Context, chatID string) (string, bool, error) {
		switch chatID {
		case "chat-hist", "chat-prev", "chat-active", "chat-recalled":
			return "peer-" + chatID, true, nil
		case "chat-other":
			return "peer-other", true, nil
		}
		return "", false, nil
	}
	g := NewGuard(st, peer)
	ctx := guestCtx()

	for _, args := range []string{
		`{"chat":"chat-active","text":"hello"}`,
		`{"chat":"chat-active","text":"hello","reply_to":"msg-other"}`,
		`{"chat":"chat-active","image":"/tmp/a.png"}`,
		`{"chat":"chat-recalled","text":"hello"}`,
		`{"chat":"chat-recalled","file":"/tmp/a.zip"}`,
		`{"chat":"chat-hist","text":"hello"}`,
		`{"chat":"chat-hist","image":"/tmp/a.png"}`,
		`{"chat":"chat-prev","text":"hello"}`,
	} {
		mustBlock(t, g, ctx, "box", "sess-guest", ToolSend, args)
	}
	mustBlock(t, g, ctx, "box", "sess-guest", ToolSendDM, `{"user":"peer-chat-hist","text":"hello"}`)
	mustBlock(t, g, ctx, "box", "sess-guest", ToolSendDM, `{"user":"peer-chat-active","image":"/tmp/a.png"}`)
	mustAllow(t, g, ctx, "box", "sess-guest", ToolSend, `{"chat":"chat-other","text":"hello"}`)
	mustAllow(t, g, ctx, "box", "sess-guest", ToolSendDM, `{"user":"peer-other","text":"hello"}`)

	// Visitor marker behaves like the scope marker.
	visitor := requestrole.WithVisitor(context.Background(), "visitor-root")
	mustBlock(t, g, visitor, "box", "sess-guest", ToolSend, `{"chat":"chat-hist","image":"/tmp/a.png"}`)

	// Store errors fail closed for guests, even to an unrelated destination.
	broken := newMemStore()
	broken.err = errors.New("store unavailable")
	gb := NewGuard(broken, peer)
	mustBlock(t, gb, ctx, "box", "sess-guest", ToolSend, `{"chat":"chat-other","text":"hello"}`)
	mustBlock(t, gb, ctx, "box", "sess-guest", ToolSendDM, `{"user":"peer-other","image":"/tmp/a.png"}`)

	// Unknown destination (legacy anchor without chat_id) fails closed.
	unknown := newMemStore()
	unknown.put(t, channelsState{ChannelAnchor: map[string]channelAnchor{"box/sess-guest": {
		Contribution: sourceChannel, ReplyTo: "msg-only", Sequence: 1,
	}}})
	gu := NewGuard(unknown, peer)
	mustBlock(t, gu, ctx, "box", "sess-guest", ToolSend, `{"chat":"chat-other","text":"hello"}`)
	mustBlock(t, gu, ctx, "box", "sess-guest", ToolSend, `{"chat":"chat-other","image":"/tmp/a.png"}`)
}

func TestGuestPeerResolverFailureFailsClosed(t *testing.T) {
	st := newMemStore()
	st.put(t, channelsState{Runs: []channelRun{runTarget("chat-1", "box", "sess-g",
		map[string]string{"chat_id": "chat-1", "chat_kind": "direct"}, "msg-1")}})
	g := NewGuard(st, func(context.Context, string) (string, bool, error) {
		return "", false, errors.New("lookup failed")
	})
	mustBlock(t, g, guestCtx(), "box", "sess-g", ToolSendDM, `{"user":"peer-any","text":"hello"}`)
	mustBlock(t, g, guestCtx(), "box", "sess-g", ToolSendDM, `{"user":"peer-any","image":"/tmp/a.png"}`)
	// Chat-addressed sends still match the source chat.
	mustBlock(t, g, guestCtx(), "box", "sess-g", ToolSend, `{"chat":"chat-1","text":"hello"}`)
}

func TestAnchorKeyEscapingAndRestartReload(t *testing.T) {
	machine, session := "box/one", "sess 1"
	key := url.PathEscape(machine) + "/" + url.PathEscape(session)
	if key != "box%2Fone/sess%201" {
		t.Fatalf("unexpected escaped key %q", key)
	}
	st := newMemStore()
	st.put(t, channelsState{
		ChannelAnchor: map[string]channelAnchor{key: {Contribution: sourceChannel, ChatID: "chat-esc", ReplyTo: "msg-1", Sequence: 1}},
		Runs: []channelRun{
			{Channel: sourceChannel, ReplyTo: "msg-1", MachineID: machine, SessionID: session},
			runTarget("chat-active", machine, session, map[string]string{"chat_id": "chat-active", "chat_kind": "direct"}, "msg-2"),
		},
	})
	raw, err := json.Marshal(channelsState{})
	if err != nil {
		t.Fatal(err)
	}
	_ = raw
	g := NewGuard(st, nil)
	ctx := context.Background()
	mustBlock(t, g, ctx, machine, session, ToolSend, `{"chat":"chat-esc","text":"legacy"}`)
	mustBlock(t, g, ctx, machine, session, ToolSend, `{"chat":"chat-active","text":"hello"}`)
	mustAllow(t, g, ctx, machine, "sess-2", ToolSend, `{"chat":"chat-active","text":"hello"}`)

	// Reload the exact persisted bytes into a new store and guard: decisions stay identical.
	reloaded := newMemStore()
	reloaded.state[ChannelsStateKey] = append([]byte(nil), st.state[ChannelsStateKey]...)
	g2 := NewGuard(reloaded, nil)
	mustBlock(t, g2, ctx, machine, session, ToolSend, `{"chat":"chat-active","text":"hello"}`)
	mustBlock(t, g2, ctx, machine, session, ToolSend, `{"chat":"chat-esc","text":"legacy"}`)
	mustAllow(t, g2, ctx, machine, "sess-2", ToolSend, `{"chat":"chat-active","text":"hello"}`)
}

func TestRawLegacyAnchorKeyFallback(t *testing.T) {
	st := newMemStore()
	st.put(t, channelsState{
		ChannelAnchor: map[string]channelAnchor{"box/sess-raw": {Contribution: sourceChannel, ChatID: "chat-raw", ReplyTo: "msg-raw", Sequence: 1}},
		Runs:          []channelRun{{Channel: sourceChannel, ReplyTo: "msg-raw", MachineID: "box", SessionID: "sess-raw"}},
	})
	g := NewGuard(st, nil)
	mustBlock(t, g, context.Background(), "box", "sess-raw", ToolSend, `{"chat":"chat-raw","text":"hello"}`)
}
