package runtime

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeTaskInstructionsCapabilityNegotiationAndFallback(t *testing.T) {
	const (
		prompt      = "Inspect the failing test."
		rules       = "Keep the accepted task scope.\nReport via report_to_supervisor."
		attachments = "<attached_images>\n/tmp/screen.png\n</attached_images>"
	)

	startHarness := func(t *testing.T, runtimeID, agent, launcher string, supportsTaskInstructions bool, onStart func(map[string]any) (any, error)) (*rpc.Peer, *rpc.Peer, string, func() []map[string]any) {
		t.Helper()
		home, err := os.MkdirTemp("/tmp", "pr2-rt-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(home) })
		cwd := filepath.Join(home, "proj")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("PERSONA_HOME", "")
		t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))

		cfg := node.LocalConfig{
			DataDir:     filepath.Join(home, ".persona"),
			AttachPath:  filepath.Join(home, "attach.sock"),
			HookPath:    filepath.Join(home, "hook.sock"),
			RuntimePath: filepath.Join(home, "runtime.sock"),
		}
		ctx, cancel := context.WithCancel(t.Context())
		transport, err := node.OpenResidentTransport(ctx, cfg)
		if err != nil {
			cancel()
			t.Fatalf("open resident transport: %v", err)
		}
		registry := &agentexec.Registry{}
		if err := agentexec.RegisterBuiltins(registry); err != nil {
			cancel()
			transport.Close()
			t.Fatalf("register builtins: %v", err)
		}
		rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
		rh.SetDriverRegistry(registry)

		hubConn, nodeConn := net.Pipe()
		extra := make(chan net.Conn, 1)
		extra <- nodeConn
		doneAttach := make(chan struct{})
		go func() {
			defer close(doneAttach)
			_ = node.AttachWithTransport(ctx, func() (*node.Node, error) {
				n, err := node.New("test")
				if err == nil {
					n.SetDriverRegistry(registry)
				}
				return n, err
			}, extra, rh, transport)
		}()

		hub := rpc.New("hub", hubConn)
		hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			return map[string]any{}, nil
		}
		doneHub := make(chan struct{})
		go func() {
			defer close(doneHub)
			_ = hub.Serve(ctx, hubConn)
		}()
		t.Cleanup(func() {
			cancel()
			_ = hubConn.Close()
			_ = nodeConn.Close()
			transport.Close()
			select {
			case <-doneAttach:
			case <-time.After(5 * time.Second):
			}
			select {
			case <-doneHub:
			case <-time.After(5 * time.Second):
			}
		})

		callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
		var bindReply map[string]any
		err = hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": true}, &bindReply)
		callCancel()
		if err != nil {
			t.Fatalf("bind node: %v", err)
		}

		var mu sync.Mutex
		var starts []map[string]any
		rtConn := dialRuntimeSocket(t, cfg.RuntimePath)
		t.Cleanup(func() { _ = rtConn.Close() })
		rtPeer := rpc.New(runtimeID, rtConn)
		rtPeer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == "session.start" {
				var params map[string]any
				_ = json.Unmarshal(raw, &params)
				mu.Lock()
				starts = append(starts, params)
				mu.Unlock()
				return onStart(params)
			}
			return map[string]any{"ok": true}, nil
		}
		go func() { _ = rtPeer.Serve(ctx, rtConn) }()

		caps := map[string]any{"start": true, "send": true, "resume": true, "interrupt": true, "close": true}
		if supportsTaskInstructions {
			caps["task_instructions"] = true
		}
		hello := map[string]any{
			"runtime":   runtimeID,
			"agent":     agent,
			"name":      runtimeID,
			"launcher":  launcher,
			"launchers": []map[string]any{{"name": launcher, "agent": agent, "display_name": runtimeID}},
			"caps":      caps,
		}
		callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
		var helloReply map[string]any
		err = rtPeer.Call(callCtx, "runtime.hello", hello, &helloReply)
		callCancel()
		if err != nil {
			t.Fatalf("runtime.hello: %v", err)
		}
		return hub, rtPeer, cwd, func() []map[string]any {
			mu.Lock()
			defer mu.Unlock()
			return append([]map[string]any(nil), starts...)
		}
	}

	t.Run("capable runtime receives dedicated task_instructions and confirms channel", func(t *testing.T) {
		const sessionID = "agy-11111111-2222-4333-8444-555555555551"
		hub, _, cwd, gotStarts := startHarness(t, "agy", "agy", "agy", true, func(params map[string]any) (any, error) {
			return map[string]any{"session": map[string]any{
				"session_id": sessionID, "cwd": params["cwd"], "agent": "agy", "launcher": "agy", "status": "working", "starting": true,
			}}, nil
		})

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var res map[string]any
		if err := hub.Call(ctx, "session.start", map[string]any{
			"cwd":               cwd,
			"launcher":          "agy",
			"prompt":            prompt,
			"task_instructions": rules,
			"task_attachments":  attachments,
			"defer_mcp":         true,
		}, &res); err != nil {
			t.Fatalf("session.start: %v", err)
		}
		if res["task_instruction_channel"] != nodekit.TaskInstructionChannelRuntime {
			t.Fatalf("task_instruction_channel = %v, want %q", res["task_instruction_channel"], nodekit.TaskInstructionChannelRuntime)
		}
		starts := gotStarts()
		if len(starts) != 1 {
			t.Fatalf("starts = %d, want 1", len(starts))
		}
		if starts[0]["task_instructions"] != rules {
			t.Fatalf("runtime task_instructions = %v, want %q", starts[0]["task_instructions"], rules)
		}
		wantPrompt := prompt + "\n\n" + attachments
		if gotPrompt, _ := starts[0]["prompt"].(string); gotPrompt != wantPrompt || strings.Contains(gotPrompt, rules) {
			t.Fatalf("runtime prompt = %q, want %q without rules", gotPrompt, wantPrompt)
		}
		if starts[0]["defer_mcp"] != true {
			t.Fatalf("expected defer_mcp=true, got %+v", starts[0])
		}
	})

	t.Run("capable engine runtime preserves dedicated task_instructions on bare resume", func(t *testing.T) {
		const sessionID = "11111111-2222-4333-8444-555555555552"
		hub, _, cwd, gotStarts := startHarness(t, proto.EnginePaseo, "claude", "paseo-claude", true, func(params map[string]any) (any, error) {
			return map[string]any{"session": map[string]any{
				"session_id": sessionID, "cwd": params["cwd"], "agent": "claude", "launcher": "paseo-claude", "status": "idle",
			}}, nil
		})

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var engineRes map[string]any
		if err := hub.Call(ctx, "engine.use", map[string]any{"engine": proto.EnginePaseo}, &engineRes); err != nil {
			t.Fatalf("engine.use: %v", err)
		}
		var startRes map[string]any
		if err := hub.Call(ctx, "session.start", map[string]any{
			"cwd":               cwd,
			"launcher":          "paseo-claude",
			"host":              proto.EnginePaseo,
			"prompt":            prompt,
			"task_instructions": rules,
		}, &startRes); err != nil {
			t.Fatalf("initial session.start: %v", err)
		}
		if startRes["task_instruction_channel"] != nodekit.TaskInstructionChannelRuntime {
			t.Fatalf("initial task_instruction_channel = %v, want %q", startRes["task_instruction_channel"], nodekit.TaskInstructionChannelRuntime)
		}

		// Bare resume on the same capable engine runtime keeps task_instructions without task_instructions_resume refusal.
		var resumeRes map[string]any
		if err := hub.Call(ctx, "session.start", map[string]any{
			"cwd":               cwd,
			"launcher":          "paseo-claude",
			"host":              proto.EnginePaseo,
			"resume_session_id": sessionID,
		}, &resumeRes); err != nil {
			t.Fatalf("bare resume on capable runtime failed: %v", err)
		}
		if resumeRes["task_instruction_channel"] != nodekit.TaskInstructionChannelRuntime {
			t.Fatalf("resume task_instruction_channel = %v, want %q", resumeRes["task_instruction_channel"], nodekit.TaskInstructionChannelRuntime)
		}
		starts := gotStarts()
		if len(starts) != 2 || starts[1]["task_instructions"] != rules {
			t.Fatalf("expected bare resume to forward persisted task_instructions, got %+v", starts)
		}
	})

	t.Run("legacy runtime without capability falls back to TaskFallback", func(t *testing.T) {
		hub, _, cwd, gotStarts := startHarness(t, "legacy-rt", "claude", "legacy-cli", false, func(params map[string]any) (any, error) {
			return map[string]any{"session": map[string]any{
				"session_id": "legacy-s1", "cwd": params["cwd"], "launcher": "legacy-cli", "status": "working",
			}}, nil
		})

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var res map[string]any
		if err := hub.Call(ctx, "session.start", map[string]any{
			"cwd":               cwd,
			"launcher":          "legacy-cli",
			"prompt":            prompt,
			"task_instructions": rules,
			"task_attachments":  attachments,
		}, &res); err != nil {
			t.Fatalf("session.start: %v", err)
		}
		if _, has := res["task_instruction_channel"]; has {
			t.Fatalf("legacy runtime unexpectedly confirmed dedicated channel: %+v", res)
		}
		starts := gotStarts()
		if len(starts) != 1 {
			t.Fatalf("starts = %d, want 1", len(starts))
		}
		if _, has := starts[0]["task_instructions"]; has {
			t.Fatalf("legacy runtime received task_instructions field: %+v", starts[0])
		}
		wantPrompt := prompt + "\n\n" + rules + "\n\n" + attachments
		if starts[0]["prompt"] != wantPrompt {
			t.Fatalf("legacy prompt = %q, want %q", starts[0]["prompt"], wantPrompt)
		}
	})

	t.Run("capable runtime reporting CLI fallback clears channel so DeferMCP stays lossless", func(t *testing.T) {
		hub, _, cwd, _ := startHarness(t, "fb-rt", "claude", "fb-cli", true, func(params map[string]any) (any, error) {
			return map[string]any{
				"session": map[string]any{
					"session_id": "fb-s1", "cwd": params["cwd"], "launcher": "fb-cli", "status": "idle", "starting": true,
				},
				"task_instructions_fallback": true,
			}, nil
		})

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var res map[string]any
		if err := hub.Call(ctx, "session.start", map[string]any{
			"cwd":               cwd,
			"launcher":          "fb-cli",
			"prompt":            prompt,
			"task_instructions": rules,
			"defer_mcp":         true,
		}, &res); err != nil {
			t.Fatalf("session.start: %v", err)
		}
		if _, has := res["task_instruction_channel"]; has {
			t.Fatalf("CLI fallback must not confirm dedicated channel: %+v", res)
		}
	})
}
