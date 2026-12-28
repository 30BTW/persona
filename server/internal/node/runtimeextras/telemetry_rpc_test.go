package runtimeextras

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

func TestNodeRPCSpanName(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   string
	}{
		{"session.items", telemetry.SpanNodeSessionItems},
		{"session.info", telemetry.SpanNodeSessionInfo},
		{"herdr.server.status", telemetry.SpanNodeMachineHerdr},
		{"herdr.server.start", telemetry.SpanNodeMachineHerdr},
		{"herdr.sessions.list", telemetry.SpanNodeMachineHerdr},
		{"ping", ""},
		{"session.send", ""},
		{"telemetry.spans", ""},
	} {
		if got := NodeRPCSpanName(tc.method); got != tc.want {
			t.Errorf("NodeRPCSpanName(%q) = %q, want %q", tc.method, got, tc.want)
		}
	}
}

func TestStartNodeSpanInEmitsRelayedReadRPCSpans(t *testing.T) {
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
	if _, err := telemetry.TakeRelayed(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	ring := causaltrace.NewRing(16)
	mgrSide, nodeSide := net.Pipe()
	defer mgrSide.Close()
	defer nodeSide.Close()
	mgr, nodePeer := rpc.New("mgr", mgrSide), rpc.New("node", nodeSide)
	nodePeer.AcceptTrace = true
	nodePeer.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		_, end := StartNodeSpanIn(ctx, ring, method)
		defer end(nil)
		return map[string]any{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = mgr.Serve(ctx, mgrSide) }()
	go func() { _ = nodePeer.Serve(ctx, nodeSide) }()

	tracedCtx := rpc.WithTrace(ctx, tp)
	for _, method := range []string{"session.info", "session.items", "herdr.server.status", "ping", "session.send"} {
		var out json.RawMessage
		if err := mgr.Call(tracedCtx, method, map[string]any{}, &out); err != nil {
			t.Fatalf("%s failed: %v", method, err)
		}
	}

	run.Stop()
	relayed, err := telemetry.TakeRelayed(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]proto.RelaySpan{}
	for _, s := range relayed.Spans {
		byName[s.Name] = s
	}
	if len(relayed.Spans) != 3 {
		t.Fatalf("got %d relayed spans %+v, want 3 read RPC spans", len(relayed.Spans), relayed.Spans)
	}
	for _, wantName := range []string{
		telemetry.SpanNodeSessionInfo,
		telemetry.SpanNodeSessionItems,
		telemetry.SpanNodeMachineHerdr,
	} {
		s, ok := byName[wantName]
		if !ok {
			t.Fatalf("missing relayed span %q; got %+v", wantName, relayed.Spans)
		}
		if string(s.TraceID) != traceHex || string(s.ParentID) != parentHex {
			t.Errorf("%s: trace=%s parent=%s, want %s/%s", wantName, s.TraceID, s.ParentID, traceHex, parentHex)
		}
	}
}

func TestBeginNodeSendEmitsRelayedRuntimeAndTerminalSpans(t *testing.T) {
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
	if _, err := telemetry.TakeRelayed(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	mgrSide, nodeSide := net.Pipe()
	defer mgrSide.Close()
	defer nodeSide.Close()
	mgr, nodePeer := rpc.New("mgr", mgrSide), rpc.New("node", nodeSide)
	nodePeer.AcceptTrace = true
	nodePeer.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "runtime.send":
			rtCtx, rtTiming := BeginNodeSend(ctx, t.Logf, "msg-agy-rt-1", "runtime")
			_ = telemetry.NodeSendOf(rtCtx).Runtime(func() (map[string]float64, error) {
				return map[string]float64{"turn": 1, "credentials": 2, "worker": 3, "process": 4, "session": 5, "sent": 6, "ready": 8}, nil
			})
			rtTiming.Handed(nil)
			rtTiming.End(nil)
		case "terminal.send":
			termCtx, termTiming := BeginNodeSend(ctx, t.Logf, "msg-agy-pane-1", "terminal")
			termTiming.Mark("typing_locked", true)
			telemetry.NodeSendOf(termCtx).Wrote(true)
			telemetry.NodeSendOf(termCtx).Confirmed(true, nil)
			termTiming.Handed(nil)
			termTiming.End(nil)
		}
		return map[string]any{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = mgr.Serve(ctx, mgrSide) }()
	go func() { _ = nodePeer.Serve(ctx, nodeSide) }()

	tracedCtx := rpc.WithTrace(ctx, tp)
	for _, m := range []string{"runtime.send", "terminal.send"} {
		var out json.RawMessage
		if err := mgr.Call(tracedCtx, m, map[string]any{}, &out); err != nil {
			t.Fatalf("%s failed: %v", m, err)
		}
	}

	run.Stop()
	relayed, err := telemetry.TakeRelayed(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byRoute := map[string]proto.RelaySpan{}
	for _, s := range relayed.Spans {
		if s.Name == "message.node" {
			byRoute[s.Strings["persona.node.route"]] = s
		}
	}
	if len(byRoute) != 2 {
		t.Fatalf("got routes %+v, want runtime and terminal", byRoute)
	}
	for route, wantPhases := range map[string][]string{
		"runtime":  {"persona.node.t.runtime_called", "persona.node.t.runtime_answered", "persona.node.t.runtime_turn", "persona.node.t.runtime_sent", "persona.node.t.input_written"},
		"terminal": {"persona.node.t.typing_locked", "persona.node.t.input_written", "persona.node.t.transcript_confirmed"},
	} {
		s := byRoute[route]
		if string(s.TraceID) != traceHex || string(s.ParentID) != parentHex {
			t.Errorf("%s: trace=%s parent=%s, want %s/%s", route, s.TraceID, s.ParentID, traceHex, parentHex)
		}
		for _, k := range wantPhases {
			if _, ok := s.Ints[k]; !ok {
				t.Errorf("%s: missing phase %s; ints=%v", route, k, s.Ints)
			}
		}
	}
}
