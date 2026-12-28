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
		return json.Marshal(map[string]any{"session": proto.Session{SessionID: "started", MachineID: machine, Cwd: "/work", State: proto.StateWorking}})
	}
	return h.conversationHub.DeviceCall(ctx, call)
}

func (h *commandHub) state(session, state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.sessions {
		if h.sessions[i].SessionID == session {
			h.sessions[i].State = state
		}
	}
}

type commandService struct {
	*assistant.Service
	hub   *commandHub
	store *recoveryStore
	n     int
}

func commands(t *testing.T, settings map[string]any) *commandService {
	t.Helper()
	now := time.Now()
	h := &commandHub{conversationHub: conversationHub{sent: map[string][]string{}}, calls: make(chan assistant.DeviceCall, 16), sessions: []proto.Session{
		{SessionID: session, MachineID: machine, Title: "A chat", Assistant: true, State: proto.StateIdle, UpdatedAt: now},
		{SessionID: "agent", MachineID: machine, Title: "Fix login", Agent: "claude", State: proto.StateWorking, UpdatedAt: now}}}
	store := &recoveryStore{settled: make(chan db.ChannelAdmission, 16)}
	for key, v := range settings {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		store.SetRaw(key, raw)
	}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	return &commandService{Service: s, hub: h, store: store}
}

// say has the owner write text in the channel, and is what the channel answered.
func (s *commandService) say(t *testing.T, text string) string {
	t.Helper()
	s.n++
	id := fmt.Sprint("m", s.n)
	raw, _ := json.Marshal(map[string]any{"id": id, "text": text, "owner": true})
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
		t.Fatal(err)
	}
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
