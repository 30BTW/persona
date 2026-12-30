package sessionops_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// An enforced-read-only Agy pane start is refused before any tab or command: the pane CLI has no OS-sandboxed
// read-only start. The refusal and its zero terminal calls are fixed from the management entry.
func TestStartAgyEnforcedReadonlyRefusedBeforeTab(t *testing.T) {
	n, h, cwd := agyTerminal(t, proto.StatusIdle)
	params := map[string]any{
		"launcher": "agy", "agent_type": "agy", "cwd": cwd,
		"session_id":       "b1111111-1111-4111-8111-111111111111",
		"enforce_readonly": true,
	}
	before := len(h.got())
	got := n.call(sessionStart, params)
	if got.code != "readonly_unsupported" {
		t.Fatalf("enforce_readonly agy start: %+v, want readonly_unsupported", got)
	}
	if len(h.got()) != before {
		t.Fatalf("the refused start reached the terminal: %v", h.got()[before:])
	}
}

// A pane work agent does not accept session.start resume: the hub must use the runtime/companion or an engine switch.
// The node refuses with work_agent_resume before touching the terminal; the resume id only has to be a valid id.
func TestStartAgyPaneResumeRefused(t *testing.T) {
	n, h, cwd := agyTerminal(t, proto.StatusIdle)
	params := map[string]any{
		"launcher": "agy", "agent_type": "agy", "cwd": cwd,
		"session_id":        "b3333333-3333-4333-8333-333333333333",
		"resume_session_id": "c3333333-3333-4333-8333-333333333333",
	}
	before := len(h.got())
	got := n.call(sessionStart, params)
	if got.code != "work_agent_resume" {
		t.Fatalf("resume agy pane start: %+v, want work_agent_resume", got)
	}
	if len(h.got()) != before {
		t.Fatalf("the refused resume reached the terminal: %v", h.got()[before:])
	}
}

// TestVisitorIsolatedRuntimeStartFoldsTaskInstructions verifies that visitor-isolated built-in AGY starts
// never confirm the dedicated "runtime" task_instructions channel (which requires mounting persona-task-rules)
// and instead fold task_instructions ahead of attachments across both immediate and defer_mcp starts.
func TestVisitorIsolatedRuntimeStartFoldsTaskInstructions(t *testing.T) {
	const (
		prompt      = "Summarize the assigned diff."
		rules       = "Keep the accepted task scope.\nReport via report_to_supervisor."
		attachments = "<attached_images>\n/tmp/screen.png\n</attached_images>"
	)
	for _, tc := range []struct {
		name     string
		sid      string
		deferMCP bool
	}{
		{name: "immediate", sid: "agy-11111111-2222-4333-8444-555555555501", deferMCP: false},
		{name: "defer_mcp", sid: "agy-11111111-2222-4333-8444-555555555502", deferMCP: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connect := builtin(t)
			n := startNode(t, nil)
			installAgy(t)

			origOnRequest := n.hub.OnRequest
			n.hub.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
				if method == assistantwire.NodeVisitorBind {
					return true, nil
				}
				return origOnRequest(ctx, method, raw)
			}
			n.configure()

			var workerPID int
			p := closable("agy", nil)
			for _, can := range []string{"start", "assistant", "assistant_environment", "guest_isolation", "task_instructions"} {
				p.caps[can] = true
			}
			p.answer = func(c *pluginConn, method string, raw json.RawMessage) (any, error) {
				if method == "session.start" {
					var req map[string]any
					_ = json.Unmarshal(raw, &req)
					if tok, _ := req["guest_token"].(string); tok != "" {
						gp, _ := req["guest_policy"].(map[string]any)
						_ = c.peer.Call(n.ctx, "session.attest_guest", map[string]any{
							"session_id":  tc.sid,
							"kind":        gp["kind"],
							"tools":       gp["tools"],
							"guest_token": tok,
							"worker_pid":  workerPID,
						}, nil)
					}
					return map[string]any{
						"session": map[string]any{
							"session_id": tc.sid, "cwd": req["cwd"], "agent": "agy", "launcher": "agy", "status": "working",
						},
					}, nil
				}
				return map[string]any{"ok": true}, nil
			}
			agy, worker := connect(n, p)
			workerPID = worker

			cwd := filepath.Join(os.Getenv("HOME"), "visitor-proj")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			got := n.call("session.start", map[string]any{
				"cwd":               cwd,
				"host":              proto.HostAgy,
				"launcher":          "agy",
				"session_id":        tc.sid,
				"visitor":           true,
				"visitor_bind":      "bind-" + tc.name,
				"prompt":            prompt,
				"task_instructions": rules,
				"task_attachments":  attachments,
				"defer_mcp":         tc.deferMCP,
			})
			if got.code != "" || got.result == "" {
				t.Fatalf("visitor-isolated session.start failed: %+v", got)
			}
			var res map[string]any
			if err := json.Unmarshal([]byte(got.result), &res); err != nil {
				t.Fatalf("decode start result: %v (%s)", err, got.result)
			}
			if ch, ok := res["task_instruction_channel"]; ok && ch != "" {
				t.Fatalf("visitor-isolated start confirmed dedicated channel %v: %s", ch, got.result)
			}
			asked := agy.asked("session.start")
			if len(asked) != 1 {
				t.Fatalf("plugin session.start calls = %d, want 1", len(asked))
			}
			var sent map[string]any
			if err := json.Unmarshal([]byte(asked[0]), &sent); err != nil {
				t.Fatalf("decode plugin session.start params: %v", err)
			}
			if _, has := sent["task_instructions"]; has {
				t.Fatalf("visitor-isolated start sent dedicated task_instructions instead of folding: %+v", sent)
			}
			wantPrompt := prompt + "\n\n" + rules + "\n\n" + attachments
			if gotPrompt, _ := sent["prompt"].(string); gotPrompt != wantPrompt {
				t.Fatalf("visitor-isolated start prompt = %q, want %q", gotPrompt, wantPrompt)
			}
		})
	}
}
