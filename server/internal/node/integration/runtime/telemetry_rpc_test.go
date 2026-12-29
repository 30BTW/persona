package runtime

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// TestNodeHandleRuntimeSendAndReadRPCSpans verifies the real Node.handle -> runtimeHandle -> reach
// wiring emits relayed read RPC spans and message.node spans with runtime phase timings.
func TestNodeHandleRuntimeSendAndReadRPCSpans(t *testing.T) {
	const (
		traceHex  = "4bf92f3577b34da6a3ce929d0e0e4736"
		parentHex = "00f067aa0ba902b7"
		tp        = "00-" + traceHex + "-" + parentHex + "-01"
	)
	run := telemetry.StartNode("v2.0.0", nil, t.Logf)
	if run == nil {
		t.Fatal("node relay telemetry did not start")
	}
	t.Cleanup(run.Stop)
	// Arm the node relay queue the way a manager pull does.
	if _, err := telemetry.TakeRelayed(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "prt-")
	if err != nil {
		t.Fatalf("mkdirtemp sockdir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(sockDir, "h.sock"))

	cfg := node.LocalConfig{
		DataDir:     filepath.Join(home, ".persona"),
		AttachPath:  filepath.Join(sockDir, "a.sock"),
		HookPath:    filepath.Join(sockDir, "k.sock"),
		RuntimePath: filepath.Join(sockDir, "r.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		t.Fatalf("open resident transport: %v", err)
	}
	defer transport.Close()

	registry := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(registry); err != nil {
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
	defer func() {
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
	}()

	callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
	var bindReply map[string]any
	if err := hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": true}, &bindReply); err != nil {
		callCancel()
		t.Fatalf("bind node: %v", err)
	}
	callCancel()

	runtimeConn := dialRuntimeSocket(t, cfg.RuntimePath)
	defer runtimeConn.Close()
	runtimePeer := rpc.New("agy-runtime", runtimeConn)
	runtimePeer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.send":
			return map[string]any{
				"ok": true,
				"timing": map[string]float64{
					"turn": 1, "credentials": 2, "worker": 3, "process": 4, "session": 5, "sent": 6, "ready": 8,
				},
			}, nil
		case "session.info":
			return map[string]any{"session": map[string]any{"session_id": "agy-rt-1", "status": "idle"}}, nil
		case "session.items":
			return map[string]any{"items": []any{}, "has_more": false}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	go func() { _ = runtimePeer.Serve(ctx, runtimeConn) }()

	hello := map[string]any{
		"runtime":  "agy",
		"agent":    "agy",
		"name":     "Antigravity",
		"launcher": "agy",
		"launchers": []map[string]any{
			{"name": "agy", "agent": "agy", "models": []map[string]any{{"id": "runtime-model"}}},
		},
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
	}
	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var helloReply map[string]any
	if err := runtimePeer.Call(callCtx, "runtime.hello", hello, &helloReply); err != nil {
		callCancel()
		t.Fatalf("runtime.hello: %v", err)
	}
	callCancel()

	if err := runtimePeer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{"session_id": "agy-rt-1", "cwd": home, "status": "idle", "agent": "agy"}},
	}); err != nil {
		t.Fatalf("runtime.sessions: %v", err)
	}

	waitFor(t, "runtime session visible via session.info", func() bool {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var out json.RawMessage
		return hub.Call(c, "session.info", map[string]any{"session_id": "agy-rt-1"}, &out) == nil
	})
	// Drain any spans produced while waiting for registration.
	if _, err := telemetry.TakeRelayed(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	tracedCtx := rpc.WithTrace(ctx, tp)
	call := func(method string, params any) {
		t.Helper()
		c, cancel := context.WithTimeout(tracedCtx, 10*time.Second)
		defer cancel()
		var out json.RawMessage
		if err := hub.Call(c, method, params, &out); err != nil {
			t.Fatalf("%s failed: %v", method, err)
		}
	}
	call("session.info", map[string]any{"session_id": "agy-rt-1"})
	call("session.items", map[string]any{"session_id": "agy-rt-1"})
	call("session.send", map[string]any{"session_id": "agy-rt-1", "text": "hello agy", "client_msg_id": "msg-agy-e2e-1"})

	run.Stop()
	relayed, err := telemetry.TakeRelayed(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]proto.RelaySpan{}
	for _, s := range relayed.Spans {
		byName[s.Name] = s
	}
	for _, wantName := range []string{
		telemetry.SpanNodeSessionInfo,
		telemetry.SpanNodeSessionItems,
		"message.node",
	} {
		s, ok := byName[wantName]
		if !ok {
			t.Fatalf("missing relayed span %q; got %+v", wantName, relayed.Spans)
		}
		if string(s.TraceID) != traceHex || string(s.ParentID) != parentHex {
			t.Errorf("%s: trace=%s parent=%s, want %s/%s", wantName, s.TraceID, s.ParentID, traceHex, parentHex)
		}
	}
	sendSpan := byName["message.node"]
	if sendSpan.Strings["persona.node.route"] != "runtime" {
		t.Errorf("message.node route = %q, want runtime", sendSpan.Strings["persona.node.route"])
	}
	for _, phaseKey := range []string{
		"persona.node.t.runtime_called",
		"persona.node.t.runtime_answered",
		"persona.node.t.runtime_turn",
		"persona.node.t.runtime_sent",
		"persona.node.t.input_written",
	} {
		if _, ok := sendSpan.Ints[phaseKey]; !ok {
			t.Errorf("message.node missing phase %s; ints=%v", phaseKey, sendSpan.Ints)
		}
	}
}
