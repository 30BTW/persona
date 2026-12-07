package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestWorkerReportQueueReplaysThroughScopedNode(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	req := nodeclient.Request{Kind: "cli.call", Name: "report_to_supervisor", Pane: "worker-pane", Args: json.RawMessage(`{"kind":"done","text":"Investigation ready"}`)}
	if _, err := nodeclient.DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return nil, nodeclient.ErrNoNode }); err != nil {
		t.Fatal(err)
	}
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	n.panes = map[string]string{"worker-pane": "worker-session"}
	n.stateReady = make(chan struct{})
	close(n.stateReady)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	nr, nw := io.Pipe()
	hr, hw := io.Pipe()
	n.peer = rpc.New("node", nw)
	manager := rpc.New("manager", hw)
	var calls atomic.Int32
	manager.OnRequest = func(_ context.Context, method string, args json.RawMessage) (any, error) {
		var call struct {
			Name, Session string
			Assistant     bool
		}
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(args, &raw)
		_ = json.Unmarshal(raw["name"], &call.Name)
		_ = json.Unmarshal(raw["session_id"], &call.Session)
		_ = json.Unmarshal(raw["assistant"], &call.Assistant)
		if method != "mcp.call" || call.Name != "report_to_supervisor" || call.Session != "worker-session" || call.Assistant {
			return proto.ErrorResult(proto.ToolErrorDeclined, "wrong scope", 0), nil
		}
		calls.Add(1)
		return proto.TextResult("Delivered to supervisor", false), nil
	}
	go func() { _ = manager.Serve(ctx, nr) }()
	go func() { _ = n.peer.Serve(ctx, hr) }()
	t.Cleanup(func() { _ = nw.Close(); _ = hw.Close() })
	ended := make(chan struct{})
	go func() { defer close(ended); n.retryWorkerReports(ctx) }()
	waitFor(t, "report acknowledgment", func() bool {
		entries, err := os.ReadDir(nodeclient.ReportQueuePath())
		return err == nil && len(entries) == 0
	})
	cancel()
	<-ended
	if calls.Load() != 1 {
		t.Fatalf("report delivered %d times", calls.Load())
	}
}

func TestQueuedReportCannotBorrowWorkerBindingFromAssistant(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	var queued nodeclient.Request
	_, err := nodeclient.DurableReportCall(t.Context(), nodeclient.Request{Kind: "cli.call", Name: "report_to_supervisor", Pane: "worker-pane", Args: json.RawMessage(`{"kind":"done","text":"result"}`)}, func(_ context.Context, raw any) ([]byte, error) {
		queued = raw.(nodeclient.Request)
		return nil, nodeclient.ErrNoNode
	})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := testNode(t)
	n.panes = map[string]string{"worker-pane": "real-worker"}
	n.procs["assistant"] = &assistantProc{id: "assistant", cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}, pidStart: procStartMark(os.Getpid())}
	if n.cliAgentCaller(queued) != "real-worker" {
		t.Fatal("fixture did not resolve forged binding")
	}
	if n.queuedReportCallerAllowed(queued) {
		t.Fatal("queued report bypassed the original Assistant caller boundary")
	}
	queued.Input = nil
	if n.queuedReportCallerAllowed(queued) {
		t.Fatal("missing original caller proof accepted")
	}
}
