package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// replyWakeWorld is a running Agent on box linked to a task supervised by owner-main.
type replyWakeWorld struct {
	s     *assistant.Service
	store *platformtest.MemStore
}

func newReplyWakeWorld(t *testing.T, setting string) *replyWakeWorld {
	t.Helper()
	ctx := context.Background()
	agentTasks := true
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "owner-main", ReplyWake: replyWake(setting), AgentTasks: &agentTasks,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newFleetTestHub(false,
		assistant.Device{ID: "box", Name: "box", Online: true, Reachable: true})
	s := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return store },
		Devices: &fleetTestDevices{hub: hub}, Logf: t.Logf,
	})
	t.Cleanup(s.Close)

	// task_plan creates the task with Origin = the calling conversation and
	// supervision, and starts the Agent the sends target.
	res := s.Tool(ctx, assistant.ToolCall{Name: "task_create", MachineID: "server", SessionID: "owner-main",
		Arguments: json.RawMessage(`{"title":"Task"}`)})
	if res.IsError {
		t.Fatalf("task_create: %s", toolText(res))
	}
	var created struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(toolText(res)), &created); err != nil || created.Task.ID == "" {
		t.Fatalf("no todo id in %q: %v", toolText(res), err)
	}
	id := created.Task.ID
	if _, err := s.TodoLink(ctx, assistant.TodoLinkParams{
		TodoID: id, MachineID: "box", SessionID: "agent-1", Cwd: "/code/x", Agent: "claude",
	}); err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	hub.sessions["box"] = []proto.Session{{
		SessionID: "agent-1", MachineID: "box", Cwd: "/code/x", Agent: "claude",
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
	}}
	hub.mu.Unlock()
	return &replyWakeWorld{s: s, store: store}
}

func (w *replyWakeWorld) send(t *testing.T, args map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	res := w.s.Tool(context.Background(), assistant.ToolCall{
		Name: "agent_send", MachineID: "server", SessionID: "owner-main", Arguments: raw,
	})
	if res.IsError {
		t.Fatalf("agent_send: %s", toolText(res))
	}
	return toolText(res)
}

func (w *replyWakeWorld) put(t *testing.T, body string) {
	t.Helper()
	rec := assistantHTTPRequest(t, w.s, http.MethodPut, "/api/v1/assistant", "", "full", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body.String())
	}
}

// The receipt is the externally observable proof that the default policy was
// applied on the real agent_send handler; the wake delivery itself is covered by
// the root package's existing agent_send_wake tests.
func TestAgentReplyWakeDefaultReceiptEndToEnd(t *testing.T) {
	for _, tc := range []struct {
		setting string
		want    string
	}{
		{"immediate", ""},
		{"deferred", "held for the fixed merge window"},
		{"none", "will not wake you"},
	} {
		t.Run(tc.setting, func(t *testing.T) {
			w := newReplyWakeWorld(t, tc.setting)
			out := w.send(t, map[string]any{
				"machine": "box", "session_id": "agent-1", "text": "go", "wait_seconds": 0,
			})
			if tc.want == "" {
				if strings.Contains(out, "wake") || strings.Contains(out, "merge window") {
					t.Fatalf("immediate receipt grew a wake note: %q", out)
				}
				return
			}
			if !strings.Contains(out, tc.want) || !strings.Contains(out, "agent_send_advanced") {
				t.Fatalf("receipt %q missing %q / advanced hint", out, tc.want)
			}
		})
	}
}

func TestAgentReplyWakeDefaultExplicitValueWinsEndToEnd(t *testing.T) {
	w := newReplyWakeWorld(t, "none")
	out := w.send(t, map[string]any{
		"machine": "box", "session_id": "agent-1", "text": "go", "wait_seconds": 0,
		"reply_wake": map[string]any{"mode": "immediate"},
	})
	if strings.Contains(out, "will not wake you") {
		t.Fatalf("explicit immediate was overridden by the default: %q", out)
	}

	w2 := newReplyWakeWorld(t, "immediate")
	out = w2.send(t, map[string]any{
		"machine": "box", "session_id": "agent-1", "text": "go", "wait_seconds": 0,
		"reply_wake": map[string]any{"mode": "none"},
	})
	if !strings.Contains(out, "will not wake you") || strings.Contains(out, "agent_send_advanced") {
		t.Fatalf("explicit none note wrong: %q", out)
	}
}

func TestAgentReplyWakeDefaultWithoutTaskStaysImmediateEndToEnd(t *testing.T) {
	store := &platformtest.MemStore{}
	if err := store.PutSetting(context.Background(), "assistant", assistant.Settings{
		MachineID: "server", Main: "owner-main", ReplyWake: replyWake("none"),
	}); err != nil {
		t.Fatal(err)
	}
	hub := newFleetTestHub(false, assistant.Device{ID: "box", Name: "box", Online: true, Reachable: true})
	hub.sessions["box"] = []proto.Session{{
		SessionID: "manual-1", MachineID: "box", Cwd: "/code/y", Agent: "claude",
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
	}}
	s := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return store },
		Devices: &fleetTestDevices{hub: hub}, Logf: t.Logf,
	})
	t.Cleanup(s.Close)

	raw, _ := json.Marshal(map[string]any{
		"machine": "box", "session_id": "manual-1", "text": "hello", "wait_seconds": 0,
	})
	res := s.Tool(context.Background(), assistant.ToolCall{
		Name: "agent_send", MachineID: "server", SessionID: "owner-main", Arguments: raw,
	})
	if res.IsError {
		t.Fatalf("agent_send: %s", toolText(res))
	}
	if out := toolText(res); strings.Contains(out, "will not wake you") {
		t.Fatalf("unsupervised send applied none default: %q", out)
	}
}

func TestAgentReplyWakeDefaultSettingAPIEndToEnd(t *testing.T) {
	w := newReplyWakeWorld(t, "")
	w.put(t, `{"agent_reply_wake_default":"deferred"}`)
	rec := assistantHTTPRequest(t, w.s, http.MethodGet, "/api/v1/assistant", "", "full", "")
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
	}
	if view["agent_reply_wake_default"] != "deferred" {
		t.Fatalf("view = %v", view["agent_reply_wake_default"])
	}
	out := w.send(t, map[string]any{
		"machine": "box", "session_id": "agent-1", "text": "go", "wait_seconds": 0,
	})
	if !strings.Contains(out, "held for the fixed merge window") {
		t.Fatalf("send after setting edit did not use it: %q", out)
	}

	// Invalid values are rejected by PUT.
	rec = assistantHTTPRequest(t, w.s, http.MethodPut, "/api/v1/assistant", "", "full",
		`{"agent_reply_wake_default":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid PUT = %d: %s", rec.Code, rec.Body.String())
	}
}

func replyWake(mode string) (s agentwait.Settings) {
	s.SetMode(mode)
	return s
}
