package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

func writeLongAgyTranscriptFixture(tb testing.TB, dataDir, convID string, steps int) string {
	tb.Helper()
	logsDir := filepath.Join(dataDir, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		tb.Fatal(err)
	}
	created := "2026-12-20T10:00:00Z"
	thinkingPad := strings.Repeat("reasoning-trace-token ", 30)
	codePad := strings.Repeat("func step() { return }\n", 60)
	toolOutPad := strings.Repeat("file-content-line-output\n", 70)
	var buf bytes.Buffer
	buf.Grow(steps * 2000)
	fmt.Fprintf(&buf, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m0","content":"start"}`+"\n", created)
	for i := 1; i < steps; i++ {
		if i%2 == 1 {
			fmt.Fprintf(&buf,
				`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":%d,"output_tokens":30,"cache_read_tokens":500,"thinking":%q,"content":"updating","tool_calls":[{"name":"default_api:write_file","args":{"Path":"/workspace/f_%d.go","Content":%q}}]}`+"\n",
				i, created, 2000+i, thinkingPad, i, codePad,
			)
		} else {
			fmt.Fprintf(&buf,
				`{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n",
				i, created, toolOutPad,
			)
		}
	}
	path := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		tb.Fatal(err)
	}
	return path
}

// TestAgySendDoesNotBlockOnConcurrentListAndUnsettledMeta verifies that sending messages
// to an active long Antigravity session (both before runtime_called and after
// runtime_answered, including AwaitList and defer observeAgyCompactionsLocked on a freshly
// updated unsettled transcript) stays fast without blocking on Writes() or LRU thrashing
// while 8 long conversations are polled concurrently by sessions.list.
func TestAgySendDoesNotBlockOnConcurrentListAndUnsettledMeta(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "pagy-")
	if err != nil {
		t.Fatalf("mkdirtemp sockdir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(sockDir, "h.sock"))

	agyDataDir := filepath.Join(home, ".gemini", "antigravity-cli")
	const numConvs = 8
	const initialSteps = 2000
	convIDs := make([]string, numConvs)
	paths := make(map[string]string, numConvs)
	sessions := make([]map[string]any, numConvs)
	for i := range numConvs {
		convID := fmt.Sprintf("11111111-2222-4333-8444-%012d", i+1)
		convIDs[i] = convID
		sid := "agy-" + convID
		paths[sid] = writeLongAgyTranscriptFixture(t, agyDataDir, convID, initialSteps)
		sessions[i] = map[string]any{
			"session_id":         sid,
			"cwd":                home,
			"status":             "idle",
			"agent":              "agy",
			"launcher":           "agy",
			"started_by_persona": true,
		}
	}
	targetSID := "agy-" + convIDs[0]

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

	var stepCounter atomic.Int64
	stepCounter.Store(initialSteps)
	runtimeConn := dialRuntimeSocket(t, cfg.RuntimePath)
	defer runtimeConn.Close()
	runtimePeer := rpc.New("agy-runtime", runtimeConn)
	runtimePeer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{
				"session": map[string]any{
					"session_id":         targetSID,
					"cwd":                home,
					"status":             "idle",
					"agent":              "agy",
					"launcher":           "agy",
					"started_by_persona": true,
				},
			}, nil
		case "session.send":
			var req struct {
				SessionID string `json:"session_id"`
				Text      string `json:"text"`
			}
			_ = json.Unmarshal(raw, &req)
			if p, ok := paths[req.SessionID]; ok {
				stepIdx := stepCounter.Add(1) - 1
				line := fmt.Sprintf(`{"step_index":%d,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"content":%q}`+"\n",
					stepIdx, time.Now().UTC().Format(time.RFC3339Nano), req.Text)
				if f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0); err == nil {
					_, _ = f.WriteString(line)
					_ = f.Close()
				}
			}
			return map[string]any{"ok": true}, nil
		case "session.info":
			return map[string]any{"session": map[string]any{"session_id": targetSID, "status": "idle"}}, nil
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
		"data_dir": agyDataDir,
		"launchers": []map[string]any{
			{"name": "agy", "agent": "agy", "models": []map[string]any{{"id": "gemini-3-pro"}}},
		},
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "close": true, "assistant": true},
	}
	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var helloReply map[string]any
	if err := runtimePeer.Call(callCtx, "runtime.hello", hello, &helloReply); err != nil {
		callCancel()
		t.Fatalf("runtime.hello: %v", err)
	}
	callCancel()

	if err := runtimePeer.Notify("runtime.sessions", map[string]any{"sessions": sessions}); err != nil {
		t.Fatalf("runtime.sessions: %v", err)
	}

	waitFor(t, "all 8 agy sessions listed", func() bool {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		var out struct {
			Sessions []map[string]any `json:"sessions"`
		}
		return hub.Call(c, "sessions.list", map[string]any{}, &out) == nil && len(out.Sessions) >= numConvs
	})

	// Start targetSID via assistant.send so Node marks it RuntimeAssistant=true, matching
	// production Assistant sessions before running concurrent sessions.list + follow-up sends.
	{
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		var out struct {
			SessionID string `json:"session_id"`
		}
		err := hub.Call(c, "assistant.send", map[string]any{
			"cwd":           home,
			"launcher":      "agy",
			"text":          "initial assistant message",
			"client_msg_id": "msg-nonblock-init",
		}, &out)
		cancel()
		if err != nil {
			t.Fatalf("initial assistant.send failed: %v", err)
		}
		if out.SessionID != targetSID {
			t.Fatalf("initial assistant.send session_id = %q, want %q", out.SessionID, targetSID)
		}
	}

	// Continuously poll sessions.list concurrently while sending messages to targetSID.
	pollCtx, stopPolls := context.WithCancel(ctx)
	pollDone := make(chan struct{})
	var listCalls atomic.Int64
	go func() {
		defer close(pollDone)
		for pollCtx.Err() == nil {
			c, cancel := context.WithTimeout(pollCtx, 5*time.Second)
			var out struct {
				Sessions []map[string]any `json:"sessions"`
			}
			if hub.Call(c, "sessions.list", map[string]any{}, &out) == nil {
				listCalls.Add(1)
			}
			cancel()
		}
	}()

	// Send 5 assistant messages to targetSID while concurrent sessions.list polls run continuously.
	// This exercises beginInput (Writes().Enter), pre-send observeAgyCompactionsLocked,
	// runtime session.send appending to the unsettled transcript, AwaitList, and post-send
	// defer observeAgyCompactionsLocked on the unsettled same-size transcript.
	var maxSend time.Duration
	for i := range 5 {
		start := time.Now()
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		var out json.RawMessage
		err := hub.Call(c, "assistant.send", map[string]any{
			"session_id":    targetSID,
			"cwd":           home,
			"launcher":      "agy",
			"text":          fmt.Sprintf("follow-up %d", i),
			"client_msg_id": fmt.Sprintf("msg-nonblock-%d", i),
		}, &out)
		cancel()
		elapsed := time.Since(start)
		if err != nil {
			stopPolls()
			<-pollDone
			t.Fatalf("assistant.send #%d failed: %v", i, err)
		}
		if elapsed > maxSend {
			maxSend = elapsed
		}
	}

	stopPolls()
	<-pollDone
	t.Logf("5 concurrent assistant.send calls completed (max=%v, concurrent sessions.list calls=%d)", maxSend, listCalls.Load())
	if maxSend > 2*time.Second {
		t.Fatalf("assistant.send blocked too long under concurrent sessions.list polling: max=%v", maxSend)
	}
}
