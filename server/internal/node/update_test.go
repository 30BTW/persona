package node

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStdioNodeRefusesRemoteUpdateWithoutResidentManager(t *testing.T) {
	n := &Node{}
	for _, method := range []string{"node.update.begin", "node.update.chunk", "node.update.commit", "node.update.abort", "node.update.confirm"} {
		_, err := n.handle(context.Background(), method, json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("%s: %v", method, err)
		}
	}
}

// sessions.list no longer carries the update_busy refusal signal — every session is hosted by a detached
// session host and handed over at the exit, so the node never reports that an update would cut busy work.
func TestSessionsListDoesNotReportUpdateBusy(t *testing.T) {
	n := assistantNode(t)
	p := testProcAt(agentexec.ProcessStart{ID: "chat"}, agentexec.ProcessRun{Busy: true}, modelExecution{})
	p.Lives()
	defer p.Gone()
	out, err := request(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out["update_busy"]; ok {
		t.Fatalf("sessions.list still reports update_busy: %v", out["update_busy"])
	}
}

// servePeer serves p on a pipe the test feeds lines into (send); framed, it first asks p for lanes as a manager does
// (rpc.Peer.EnableLanes) and waits until p writes frames. end closes the input and waits for Serve.
func servePeer(t *testing.T, p *rpc.Peer, framed bool) (send func(line string), end func()) {
	t.Helper()
	r, w := io.Pipe()
	done := make(chan struct{})
	go func() { _ = p.Serve(context.Background(), r); close(done) }()
	send = func(line string) {
		if _, err := w.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if framed {
		p.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
		send(`{"id":"h0","method":"rpc.lanes","params":{"versions":[1]}}`)
		waitFor(t, "the output framed", p.Framed)
	}
	return send, func() { w.Close(); <-done }
}
