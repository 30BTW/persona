package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type deferredTaskChannelHub struct {
	*cleanupTestHub
	mu      sync.Mutex
	channel string
	starts  []map[string]any
}

func (h *deferredTaskChannelHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case w.DeviceLaunchersList:
		return json.Marshal(map[string]any{
			"launchers": []proto.Launcher{
				{Name: "claude", Agent: "claude"},
				{Name: "agy", Agent: "agy", Source: "agy", BuiltinCompanion: true},
			},
		})
	case w.DeviceSessionStart:
		var params map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &params)
		h.mu.Lock()
		h.starts = append(h.starts, params)
		ch := h.channel
		h.mu.Unlock()
		resp := map[string]any{
			"session": proto.Session{
				SessionID: "s1", MachineID: p.Device, Cwd: "/code/app",
				Agent: "agy", Launcher: "agy", Starting: params["defer_mcp"] == true, Status: proto.StatusIdle,
			},
		}
		if ch != "" {
			resp["task_instruction_channel"] = ch
		}
		return json.Marshal(resp)
	}
	return h.cleanupTestHub.DeviceCall(ctx, p)
}

func TestAgyDeferredStartTaskInstructionChannelContract(t *testing.T) {
	for _, tc := range []struct {
		name              string
		channel           string
		wantRulesInPhase2 bool
	}{
		{name: "dedicated runtime channel omits task_instructions from phase 2 send", channel: "runtime", wantRulesInPhase2: false},
		{name: "unconfirmed legacy reply keeps task_instructions in phase 2 send", channel: "", wantRulesInPhase2: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := newWorkspaceStartHub("/example/home", "/code/app")
			ws.devices = []assistant.Device{
				{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
				{ID: "box", Name: "Box", Home: "/example/home", Online: true, Reachable: true, TaskInstructions: true},
			}
			hub := &deferredTaskChannelHub{
				cleanupTestHub: &cleanupTestHub{workspaceStartHub: ws},
				channel:        tc.channel,
			}
			s := newService(assistant.Options{Hub: hub, Logf: func(string, ...any) {}})
			requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]string{"machine_id": "server", "main": "conv1"})

			out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
				"title":     "Check deferred task instructions",
				"goal":      "Verify deferred activation prompt handling",
				"role":      "leader",
				"machine":   "box",
				"launcher":  "agy",
				"cwd":       "/code/app",
				"workspace": "none",
				"why":       "box has the repo",
				"prompt":    "Inspect the failing tests.",
				"done_when": []string{"Report results"},
			}}})
			planID := cleanupPlanID.FindString(out)
			if err != nil || planID == "" {
				t.Fatalf("task_plan failed: err=%v out=%s", err, out)
			}

			var sentText string
			waitWorkspaceCond(t, "deferred phase-2 send to s1", func() bool {
				hub.resumeFakeHub.mu.Lock()
				defer hub.resumeFakeHub.mu.Unlock()
				for _, m := range hub.resumeFakeHub.sends {
					if m["session_id"] == "s1" {
						sentText, _ = m["text"].(string)
						return sentText != ""
					}
				}
				return false
			})

			hub.mu.Lock()
			starts := append([]map[string]any(nil), hub.starts...)
			hub.mu.Unlock()
			if len(starts) != 1 || starts[0]["defer_mcp"] != true {
				t.Fatalf("expected one deferred agy start, got %+v", starts)
			}
			rawPrompt, _ := starts[0]["prompt"].(string)
			instructions, _ := starts[0]["task_instructions"].(string)
			if instructions == "" {
				t.Fatalf("expected non-empty task_instructions in phase-1 start: %+v", starts[0])
			}
			if !strings.Contains(sentText, rawPrompt) {
				t.Fatalf("phase-2 send lost prompt: sent=%q rawPrompt=%q", sentText, rawPrompt)
			}
			hasRules := strings.Contains(sentText, instructions)
			if hasRules != tc.wantRulesInPhase2 {
				t.Fatalf("phase-2 send contains task_instructions = %v, want %v (sent=%q)", hasRules, tc.wantRulesInPhase2, sentText)
			}
		})
	}
}
