//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// commandHub is a computer with one Persona conversation and one coding agent; calls are what the commands had it do.
type commandHub struct {
	conversationHub
	sessions []proto.Session
	calls    chan assistant.DeviceCall
	refuse   error // why no agent can be started
}

func newCommandHub() *commandHub {
	now := time.Now()
	return &commandHub{conversationHub: conversationHub{sent: map[string][]string{}}, calls: make(chan assistant.DeviceCall, 16), sessions: []proto.Session{
		{SessionID: session, MachineID: machine, Title: "A chat", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		{SessionID: "agent", MachineID: machine, Title: "Fix login", Agent: "claude", State: proto.StateWorking, UpdatedAt: now}}}
}

func (h *commandHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	sessions := slices.Clone(h.sessions)
	h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"complete": true, "devices": []assistantwire.Device{{ID: machine, Name: "Worker", Online: true, Reachable: true}}})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": sessions})
	case assistantwire.DeviceSessionGet:
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		i := slices.IndexFunc(sessions, func(s proto.Session) bool { return s.SessionID == p.SessionID })
		if i < 0 {
			return json.RawMessage(`{"ok":false}`), nil
		}
		return json.Marshal(map[string]any{"ok": true, "session": sessions[i]})
	case assistantwire.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": []proto.Launcher{{Name: "claude", Source: "builtin", Agent: "claude"}}})
	case assistantwire.DeviceSessionStart, "session.interrupt", "session.switch_model":
		h.calls <- call
		if h.refuse != nil {
			return nil, h.refuse
		}
		started := proto.Session{SessionID: "started", MachineID: machine, Cwd: "/work", Agent: "claude", State: proto.StateWorking, Status: proto.StatusWorking}
		if call.Method == assistantwire.DeviceSessionStart {
			h.mu.Lock()
			h.sessions = append(h.sessions, started)
			h.mu.Unlock()
		}
		return json.Marshal(map[string]any{"session": started})
	}
	return h.conversationHub.DeviceCall(ctx, call)
}

func (h *commandHub) state(session, state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.sessions {
		if h.sessions[i].SessionID == session {
			h.sessions[i].State, h.sessions[i].Status = state, ""
		}
	}
}

type commandService struct {
	*assistant.Service
	hub *commandHub
	n   int
}

func commands(t *testing.T, settings map[string]any) *commandService {
	t.Helper()
	store := &recoveryStore{settled: make(chan db.ChannelAdmission, 16)}
	for key, v := range settings {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		store.SetRaw(key, raw)
	}
	return commandsOn(t, newCommandHub(), store)
}

func commandsOn(t *testing.T, h *commandHub, store assistant.Store) *commandService {
	t.Helper()
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	return &commandService{Service: s, hub: h}
}

// receive has the owner's message id come from the channel, in thread ("": in none).
func (s *commandService) receive(t *testing.T, id, thread, text string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"id": id, "text": text, "owner": true, "thread": thread})
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
		t.Fatal(err)
	}
}

// say has the owner write text in the channel, and is what the channel answered.
func (s *commandService) say(t *testing.T, text string) string {
	t.Helper()
	return s.sayIn(t, "", text)
}

func (s *commandService) sayIn(t *testing.T, thread, text string) string {
	t.Helper()
	s.n++
	id := fmt.Sprint("m", s.n)
	s.receive(t, id, thread, text)
	var said []string
	if !eventually(t, 10*time.Second, func() bool {
		_, sent := s.hub.seen()
		said = sent[id]
		return len(said) > 0
	}) {
		t.Fatalf("%s was not answered", text)
	}
	return strings.Join(said, "\n")
}

// goesTo is the conversation that an ordinary message in thread is sent to.
func (s *commandService) goesTo(t *testing.T, thread string) string {
	t.Helper()
	s.n++
	before, _ := s.hub.seen()
	s.receive(t, fmt.Sprint("m", s.n), thread, "Go on")
	var asks []map[string]any
	if !eventually(t, 10*time.Second, func() bool { asks, _ = s.hub.seen(); return len(asks) > len(before) }) {
		_, sent := s.hub.seen()
		t.Fatalf("a message in %q went nowhere; the channel said %v", thread, sent)
	}
	id, _ := asks[len(asks)-1]["session_id"].(string)
	return id
}

// ends has the started agent end its turn until message id was answered with n texts, the command's own answer included.
func (s *commandService) ends(t *testing.T, id string, n int) []string {
	t.Helper()
	s.hub.state("started", proto.StateUnread)
	var said []string
	if !eventually(t, 20*time.Second, func() bool {
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: machine, SessionID: "started"})
		_, sent := s.hub.seen()
		said = sent[id]
		return len(said) >= n
	}) {
		t.Fatalf("message %s was answered with %q", id, said)
	}
	return said
}

func (s *commandService) called(t *testing.T, method string) map[string]any {
	t.Helper()
	select {
	case call := <-s.hub.calls:
		var p map[string]any
		if err := json.Unmarshal(call.Params, &p); err != nil || call.Method != method {
			t.Fatalf("called %s %s (%v), want %s", call.Method, call.Params, err, method)
		}
		return p
	case <-time.After(5 * time.Second):
		t.Fatalf("%s was not called", method)
		return nil
	}
}

func (s *commandService) idle(t *testing.T) {
	t.Helper()
	select {
	case call := <-s.hub.calls:
		t.Fatalf("called %s %s", call.Method, call.Params)
	default:
	}
}

func botText(key string, args ...i18n.Args) string {
	return i18n.T(i18n.En, "assistant-feishu_cards."+key, args...)
}

// An agent picked with /agents is no Persona conversation: its model is refused, as in the Lark bot.
func TestPluginAgentHasNoChatModel(t *testing.T) {
	t.Parallel()
	s := commands(t, nil)
	if got := s.say(t, "/agents"); !strings.Contains(got, "1. Fix login · Worker") {
		t.Fatalf("/agents: %q", got)
	}
	if got := s.say(t, "/agents 1"); !strings.Contains(got, "Fix login") {
		t.Fatalf("/agents 1: %q", got)
	}
	for _, text := range []string{"/modellist", "/modelchange opus"} {
		if got := s.say(t, text); got != botText("model_unavailable") {
			t.Fatalf("%s: %q", text, got)
		}
	}
	s.idle(t)
}

// A conversation whose turn is over has nothing to stop; one at work is interrupted once.
func TestPluginStopNeedsATurn(t *testing.T) {
	t.Parallel()
	s := commands(t, nil)
	s.say(t, "/agents 1")
	s.hub.state("agent", proto.StateIdle)
	if got := s.say(t, "/stop"); got != botText("nothing_running") {
		t.Fatalf("/stop after the turn: %q", got)
	}
	s.idle(t)
	s.hub.state("agent", proto.StateWorking)
	if got := s.say(t, "/stop"); got != botText("stopped", i18n.Args{"label": "Fix login"}) {
		t.Fatalf("/stop: %q", got)
	}
	if p := s.called(t, "session.interrupt"); p["session_id"] != "agent" {
		t.Fatalf("interrupted %v", p)
	}
	s.idle(t)
}

// /start runs on what "New Agent" is set to, as the Lark bot's form does.
func TestPluginStartUsesTheNewAgentModel(t *testing.T) {
	t.Parallel()
	s := commands(t, map[string]any{models.ModelKey("agent.new"): models.ModelRecord{Revision: 1,
		Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "agents-default", Effort: "high"}}})
	if got := s.say(t, "/start fix the build"); !strings.Contains(got, "/work") {
		t.Fatalf("/start: %q", got)
	}
	if p := s.called(t, assistantwire.DeviceSessionStart); p["launcher"] != "claude" || p["model"] != "agents-default" || p["effort"] != "high" || p["prompt"] != "fix the build" {
		t.Fatalf("started with %v", p)
	}
	s.idle(t)
}

// The turn an agent is started with is answered like any message's: its answer comes back once. The message after it
// gets its own answer, and the same command delivered again starts nothing.
func TestPluginStartAnswersOnce(t *testing.T) {
	t.Parallel()
	s := commands(t, nil)
	s.say(t, "/start fix the build")
	s.called(t, assistantwire.DeviceSessionStart)
	s.hub.add(input("", "fix the build"), says("The build is fixed."))
	s.receive(t, "next", "", "And the docs?")
	if !eventually(t, 10*time.Second, func() bool { asks, _ := s.hub.seen(); return len(asks) == 1 }) {
		t.Fatal("the next message was not sent")
	}
	s.hub.add(input("examplechat-next", "And the docs?"), says("The docs are done."))
	if said := s.ends(t, "m1", 2); said[1] != "The build is fixed." {
		t.Fatalf("/start was answered with %q", said)
	}
	if said := s.ends(t, "next", 1); said[0] != "The docs are done." {
		t.Fatalf("the next message was answered with %q", said)
	}
	s.receive(t, "m1", "", "/start fix the build")
	s.say(t, "/status") // after the command, if that was taken again
	s.idle(t)
	if _, sent := s.hub.seen(); len(sent["m1"]) != 2 || len(sent["next"]) != 1 {
		t.Fatalf("sent %v", sent)
	}
}

// An agent that cannot be started leaves nothing to wait for.
func TestPluginStartThatFailsIsNotFollowed(t *testing.T) {
	t.Parallel()
	store := &recoveryStore{settled: make(chan db.ChannelAdmission, 16)}
	h := newCommandHub()
	h.refuse = errors.New("no launcher")
	s := commandsOn(t, h, store)
	if got := s.say(t, "/start fix the build"); !strings.Contains(got, "no launcher") {
		t.Fatalf("/start: %q", got)
	}
	if raw, _ := store.Raw("channels.state"); strings.Contains(string(raw), "examplechat_m1") {
		t.Fatalf("still waits: %s", raw)
	}
	if got := s.say(t, "/status"); strings.Contains(got, "Waiting on") {
		t.Fatalf("/status: %q", got)
	}
}

// Switching inside a thread moves that thread alone, and outside one the channel alone.
func TestPluginSwitchInAThreadMovesTheThread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ command, want string }{{"/list 1", session}, {"/agents 1", "agent"}, {"/start fix the build", "started"}} {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			s := commands(t, nil)
			other := map[string]string{session: "/agents 1", "agent": "/list 1", "started": "/list 1"}[tc.want]
			where := map[string]string{"/agents 1": "agent", "/list 1": session}[other]
			s.say(t, other)
			s.sayIn(t, "topic", other)
			s.sayIn(t, "topic", tc.command)
			for thread, want := range map[string]string{"topic": tc.want, "": where} {
				if got := s.goesTo(t, thread); got != want {
					t.Errorf("after %s in a thread, a message in %q went to %q, want %q", tc.command, thread, got, want)
				}
			}
			s.say(t, tc.command)
			s.sayIn(t, "topic", other)
			for thread, want := range map[string]string{"topic": where, "": tc.want} {
				if got := s.goesTo(t, thread); got != want {
					t.Errorf("after %s in the channel, a message in %q went to %q, want %q", tc.command, thread, got, want)
				}
			}
		})
	}
}
