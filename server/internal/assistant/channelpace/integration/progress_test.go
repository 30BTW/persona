//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// progressHub is the conversation with its state, and the chat as the owner sees it: its messages, by number.
type progressHub struct {
	conversationHub
	caps  channel.Capabilities
	sess  proto.Session
	chat  []string
	calls int // messages sent or changed
	looks int // at the conversation: the run is followed, and its progress looked at, after each
}

func (h *progressHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	sess := h.sess
	if call.Method == assistantwire.DeviceSessionGet {
		h.looks++
	}
	h.mu.Unlock()
	switch call.Method {
	case assistantwire.DeviceSessionGet:
		return json.Marshal(map[string]any{"ok": true, "session": sess})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []proto.Session{sess}})
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"complete": true, "devices": []assistantwire.Device{{ID: machine, Name: "Worker", Online: true, Reachable: true}}})
	}
	return h.conversationHub.DeviceCall(ctx, call)
}

func (h *progressHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID != assistant.AppChannels {
		return h.conversationHub.AppCall(ctx, call)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var p struct {
		Text      string `json:"text"`
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(call.Params, &p)
	switch call.Method {
	case assistant.ChannelsList:
		return json.Marshal(map[string]any{"channels": []channel.View{{ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM,
			Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected, Capabilities: h.caps}}})
	case assistant.ChannelsSend:
		h.calls++
		h.chat = append(h.chat, p.Text)
		return json.RawMessage(fmt.Sprintf(`{"message_id":"%d"}`, len(h.chat)-1)), nil
	case assistantwire.ChannelsEdit:
		h.calls++
		var n int
		if _, err := fmt.Sscan(p.MessageID, &n); err != nil || n >= len(h.chat) {
			return nil, fmt.Errorf("no message %q", p.MessageID)
		}
		h.chat[n] = p.Text
	}
	return json.RawMessage(`{}`), nil
}

// turn sets what the conversation is doing: at work, or idle with some background agents.
func (h *progressHub) turn(status string, background int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sess.Status, h.sess.Subagents = status, make([]proto.Subagent, background)
	for i := range h.sess.Subagents {
		h.sess.Subagents[i].Running = true
	}
}

func (h *progressHub) shows(t *testing.T, s *assistant.Service, want ...string) {
	t.Helper()
	var chat []string
	if !eventually(t, 20*time.Second, func() bool {
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: machine, SessionID: session})
		h.mu.Lock()
		defer h.mu.Unlock()
		chat = slices.Clone(h.chat)
		return slices.EqualFunc(chat, want, strings.HasPrefix)
	}) {
		t.Fatalf("the chat shows %q, want %q", chat, want)
	}
}

func progress(t *testing.T, caps channel.Capabilities, ext map[string]string) (*assistant.Service, *progressHub) {
	t.Helper()
	h := &progressHub{conversationHub: conversationHub{sent: map[string][]string{}}, caps: caps,
		sess: proto.Session{SessionID: session, MachineID: machine, Assistant: true, Status: proto.StatusWorking}}
	h.add(input("examplechat-a1", "Run the tests"), toolUse)
	s := followingOn(t, h, []*channel.Run{{ID: "examplechat_a1", Channel: "examplechat", MachineID: machine, SessionID: session, ReplyTo: "a1",
		MsgIDs: []string{"examplechat-a1"}, Started: time.Now().Add(-time.Minute), Seen: true, Ext: ext}})
	return s, h
}

var direct = map[string]string{"chat_kind": "direct"}

const working, finished = "Working · ", "Finished · "

// One message says what the turn is doing and becomes the answer. While background work goes on the run waits for its
// next turn, whose progress is a message of its own: the first answer stays.
func TestPluginProgressBecomesTheAnswer(t *testing.T) {
	t.Parallel()
	s, h := progress(t, channel.Capabilities{MaxText: 4000, Progress: true, Typing: true}, direct)
	h.shows(t, s, working)
	h.add(toolResult, says("Started the tests."))
	h.turn(proto.StatusIdle, 1)
	h.shows(t, s, "Started the tests.")
	h.add(proto.Item{Role: "system", Kind: proto.KindNotice, Text: "Background command finished", Wake: true}, toolUse)
	h.turn(proto.StatusWorking, 0)
	h.shows(t, s, "Started the tests.", working)
	h.add(toolResult, says("All green."))
	h.turn(proto.StatusIdle, 0)
	h.shows(t, s, "Started the tests.", "All green.")
}

// A turn that ends with nothing to say, here because the owner went on in the app, closes its progress message.
func TestPluginProgressClosesWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	s, h := progress(t, channel.Capabilities{MaxText: 4000, Progress: true}, direct)
	h.add(toolResult, says("Started the tests."))
	h.turn(proto.StatusIdle, 1)
	h.shows(t, s, "Started the tests.")
	h.add(proto.Item{Role: "system", Kind: proto.KindNotice, Text: "Background command finished", Wake: true}, toolUse)
	h.turn(proto.StatusWorking, 0)
	h.shows(t, s, "Started the tests.", working)
	h.add(toolResult, input("app-7", "deploy the app"), says("Deployed."))
	h.turn(proto.StatusIdle, 0)
	h.shows(t, s, "Started the tests.", finished)
}

// An answer of several pieces is sent as always, and the progress message says that the turn is over.
func TestPluginProgressBeforeALongAnswer(t *testing.T) {
	t.Parallel()
	s, h := progress(t, channel.Capabilities{MaxText: 60, Progress: true}, direct)
	h.shows(t, s, working)
	first, second := strings.Repeat("a", 50), strings.Repeat("b", 50)
	h.add(toolResult, says(first+"\n\n"+second))
	h.turn(proto.StatusIdle, 0)
	h.shows(t, s, finished, first, second)
}

// A channel that cannot change a message, and a chat others read, get the answer alone.
func TestPluginWithoutProgressIsSentTheAnswerAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		caps channel.Capabilities
		ext  map[string]string
	}{
		"no edits":      {channel.Capabilities{MaxText: 4000, Typing: true}, direct},
		"a group":       {channel.Capabilities{MaxText: 4000, Progress: true}, map[string]string{"chat_kind": "group", "chat_id": "g"}},
		"on their name": {channel.Capabilities{MaxText: 4000, Progress: true}, map[string]string{"public": "1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, h := progress(t, tc.caps, tc.ext)
			if !eventually(t, 20*time.Second, func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.looks >= 3
			}) {
				t.Fatal("the run was not followed")
			}
			h.add(toolResult, says("All green."))
			h.turn(proto.StatusIdle, 0)
			h.shows(t, s, "All green.")
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.calls != 1 {
				t.Fatalf("%d messages were sent or changed", h.calls)
			}
		})
	}
}

// A request that a later one takes in says so where its progress was.
func TestPluginProgressOfAFoldedRequest(t *testing.T) {
	t.Parallel()
	s, h := progress(t, channel.Capabilities{MaxText: 4000, Progress: true, Threads: true}, map[string]string{"chat_kind": "direct", "chat_id": "c", "reply_scope": "chat:direct"})
	h.shows(t, s, working)
	raw := json.RawMessage(`{"id":"a2","text":"And the docs","owner":true,"chat_kind":"direct","chat_id":"c","target_override":{"kind":"conversation","machine_id":"` + machine + `","session_id":"` + session + `"}}`)
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
		t.Fatal(err)
	}
	h.shows(t, s, i18n.T(i18n.En, "assistant-feishu.folded"))
}
