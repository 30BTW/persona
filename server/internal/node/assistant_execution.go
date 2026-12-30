package node

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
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
	n.mu.Lock()
	status, recovery := n.processes.Status(id), n.recoveryReg().Lookup(id)
	recovering := recovery != nil && recovery.running
	n.mu.Unlock()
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
func (n *Node) Assistants() *nodeassistant.Owner { return &n.processes }

// assistantInput builds the request input with the root-owned services the owner calls back into.
func (n *Node) assistantInput(hubAt time.Time) nodeassistant.Input {
	return nodeassistant.NewInput(hubAt, assistantRuntimeDriver{n}, assistantStopEffects{n}, n.assistantExec().Execution())
}

// resolveAssistant binds one request for assistant conversation id ("": a new one) to what acts on it. The caller has
// settled that the conversation is the assistant's, and waited for the records where its operation does.
func (n *Node) resolveAssistant(_ context.Context, id string, in nodeassistant.Input) (nodeassistant.Target, agentexec.Binding, error) {
	target, err := n.processes.Bind(id, in)
	if err != nil {
		return nodeassistant.Target{}, agentexec.Binding{}, err
	}
	return target, target.Binding(), nil
}

// assistantRuntimeDriver reaches the runtime that has a conversation at the moment it is asked.
type assistantRuntimeDriver struct{ n *Node }

func (d assistantRuntimeDriver) Carries(id string) bool { return d.n.runtimeAssistant(id) }

func (d assistantRuntimeDriver) Interrupt(ctx context.Context, b agentexec.Binding, req agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	if err := d.n.assistantInterruptRuntime(ctx, string(b.SessionID), req.Source, req.Reason); err != nil {
		return 0, err
	}
	return agentexec.InterruptRequested, nil
}

// Close stops a runtime-carried conversation: startup authorizations go, a Cursor ACP connection gets its empty close
// request, and the other runtimes only have a Working turn interrupted. An idle or missing row is success.
func (d assistantRuntimeDriver) Close(ctx context.Context, b agentexec.Binding, _ agentexec.CloseRequest) (agentexec.CloseAnswer, error) {
	id := string(b.SessionID)
	n := d.n
	n.runtimes.revokeOriginStartsForSession(nil, id)
	n.runtimes.revokeGuestStartsForSession(nil, id)
	if h, _, _ := n.runtimes.belongs(id); h != nil && h.id() == cursor.ECursorACPRuntimeID {
		return agentexec.CloseAnswer{}, n.closeCursorACPAssistantSession(ctx, h, id)
	}
	if n.isCursorACPSession(id) {
		if ch := n.cursorACPRuntime(); ch != nil {
			return agentexec.CloseAnswer{}, n.closeCursorACPAssistantSession(ctx, ch, id)
		}
	}
	if s, _, listed := n.runtimes.rowOf(id); listed && s.Status == proto.StatusWorking {
		if err := n.assistantInterruptRuntime(ctx, id, "session_close", "assistant_session_close"); err != nil && rpcCode(err) != proto.CodeTurnOverBackground {
			return agentexec.CloseAnswer{}, err
		}
	}
	return agentexec.CloseAnswer{}, nil
}

// ObserveUpdate runs the full assistant activity read for one referenced
// process; the root assembles the inventory rows as before.
func (n *Node) ObserveUpdate(ctx context.Context, ref nodeassistant.Ref) ([]nodeclient.UpdateActivity, string, error) {
	if ref.Process() == nil {
		return nil, "", errors.New("assistant process reference is unknown")
	}
	return n.observeUpdateAssistant(ctx, ref.Process())
}
