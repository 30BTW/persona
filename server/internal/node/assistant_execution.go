package node

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistantExecution reads only registered assistant processes or their owning runtime.
// Launcher preferences, a warm spare, and transcripts do not prove execution.
func (n *Node) assistantExecution(ctx context.Context, id string) proto.AssistantExecution {
	out := proto.AssistantExecution{State: proto.ExecutionUnknown}
	if id == "" {
		return out
	}
	recovering := false
	status := n.Assistants().Status(id, func() {
		recovery := n.recoveryReg().Lookup(id)
		recovering = recovery != nil && recovery.running
	})
	if status.Alive {
		out.Source, out.Harness = "native", status.Agent
		out.Mode, out.ModeNote = status.Mode, status.ModeNote
		out.State = proto.ExecutionRunning
		if !status.Ready {
			out.State = proto.ExecutionStarting
		}
		host, _ := os.Hostname()
		out.Location = executionLocation(&proto.ExecutionLocation{
			Host: host, Container: os.Getenv("PERSONA_EXECUTION_CONTAINER"),
		})
		return out
	}
	if recovering {
		out.State = proto.ExecutionStarting
		return out
	}
	if row, h, ok := n.runtimes.rowOf(id); ok && n.isAssistantSession(id) {
		return runtimeAssistantExecution(ctx, id, row, h)
	}
	if n.isAssistantSession(id) {
		if h, _, known := n.runtimes.belongs(id); known || runtimeSessionID(id) {
			out.Source = "runtime"
			if h == nil {
				out.State = proto.ExecutionOffline
			}
		} else {
			if n.state.isLoading() {
				return out
			}
			out.State, out.Source, out.StopCause = proto.ExecutionStopped, "native", n.stopCause(id)
		}
	}
	return out
}

func runtimeAssistantExecution(ctx context.Context, id string, row proto.Session, h *runtimeConn) proto.AssistantExecution {
	out := proto.AssistantExecution{
		State: proto.ExecutionStateForSessionStatus(row.Status), Source: "runtime", RuntimeConnected: true,
		Harness: row.Agent, HarnessLabel: row.AgentLabel,
	}
	if row.Starting {
		out.State = proto.ExecutionStarting
	}
	h.mu.Lock()
	capable, peer := h.hello.Caps.Execution, h.peer
	h.mu.Unlock()
	if !capable || peer == nil {
		return out
	}
	// Some runtimes execute elsewhere even when they connect through a local socket.
	// Never attach this node's hostname or container to an external runtime's row.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var report proto.AssistantExecution
	if err := peer.Call(ctx, "session.execution", map[string]string{"session_id": id}, &report); err != nil {
		// The inventory can still tell us which harness owns the conversation.
		out.State = proto.ExecutionUnknown
		return out
	}
	switch report.State {
	case proto.ExecutionStarting, proto.ExecutionRunning, proto.ExecutionStopped, proto.ExecutionOffline:
		out.State = report.State
		out.Location = executionLocation(report.Location)
	default:
		out.State = proto.ExecutionUnknown
	}
	return out
}

func executionLocation(in *proto.ExecutionLocation) *proto.ExecutionLocation {
	if in == nil {
		return nil
	}
	label := func(value string) string {
		r := []rune(strings.Join(strings.Fields(value), " "))
		return string(r[:min(len(r), 160)])
	}
	out := &proto.ExecutionLocation{Host: label(in.Host), Container: label(in.Container)}
	if *out == (proto.ExecutionLocation{}) {
		return nil
	}
	return out
}

// Assistants answers what n's assistant processes are.
func (n *Node) Assistants() nodeassistant.View { return nodeassistant.NewView(&n.mu, &n.processes, n) }

// ObserveUpdate runs the full assistant activity read for one referenced
// process; the root assembles the inventory rows as before.
func (n *Node) ObserveUpdate(ctx context.Context, ref nodeassistant.Ref) ([]nodeclient.UpdateActivity, string, error) {
	if ref.Process() == nil {
		return nil, "", errors.New("assistant process reference is unknown")
	}
	return n.observeUpdateAssistant(ctx, ref.Process())
}
