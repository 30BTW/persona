package assistant

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

type discardControlWriter struct{}

func (discardControlWriter) Write(b []byte) (int, error) { return len(b), nil }
func (discardControlWriter) Close() error                { return nil }

// controlLines keeps what is written to a process.
type controlLines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *controlLines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(b)
}

func (l *controlLines) Close() error { return nil }

func (l *controlLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func waitForControl(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick, end := time.NewTicker(time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-end:
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func starting(s agentexec.ProcessStart) *Process {
	p := NewProcess(s, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	p.WatchedOn(nil, nil, false)
	return p
}

// Virtual time covers a CLI that has no startup output until it handles a
// control, the readiness transition, and the ordinary warm-control deadline.
func TestAssistantColdStartControlBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := starting(agentexec.ProcessStart{Agent: "claude", Stdin: discardControlWriter{}, Born: time.Now()})
		done := make(chan error, 1)
		go func() { done <- p.Control(context.Background(), map[string]any{"subtype": "set_permission_mode"}) }()
		synctest.Wait()
		time.Sleep(20 * time.Second) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("startup used normal deadline: %v", err)
		default:
		}
		p.Started()
		synctest.Wait()
		time.Sleep(14 * time.Second) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("readiness did not reset deadline: %v", err)
		default:
		}
		p.ControlResponse(agentexec.ControlResponse{RequestID: "persona-1", Subtype: "success"})
		synctest.Wait()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		err := p.Control(context.Background(), map[string]any{"subtype": "set_permission_mode"})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != 15*time.Second {
			t.Fatalf("warm deadline = %v after %v", err, time.Since(began))
		}
	})
}

func TestAssistantColdStartDormantSpareBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := starting(agentexec.ProcessStart{Agent: "claude", Stdin: discardControlWriter{}, Born: time.Now().Add(-2 * time.Minute)})
		done := make(chan error, 1)
		go func() { done <- p.Control(context.Background(), map[string]any{"subtype": "set_permission_mode"}) }()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("dormant spare given no response budget: %v", err)
		default:
		}
		p.ControlResponse(agentexec.ControlResponse{RequestID: "persona-1", Subtype: "success"})
		synctest.Wait()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// External adapters invoke their CLI directly, without interactive-shell init.
func TestAssistantColdStartDirectAdapterReportsAssistantStage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := starting(agentexec.ProcessStart{Agent: "claude", Stdin: discardControlWriter{}, Born: time.Now(), Launcher: proto.ExternalLauncherName("adapter", "target")})
		err := p.Control(context.Background(), map[string]any{"subtype": "set_permission_mode"})
		var timeout *ControlTimeoutError
		if !errors.As(err, &timeout) || timeout.stage != "assistant_ready_timeout" {
			t.Fatalf("direct adapter timeout = %v", err)
		}
	})
}

func newTestClaudeControl(stdin io.WriteCloser) testkit.ClaudeControl {
	p := NewProcess(agentexec.ProcessStart{Stdin: stdin}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	if stdin == nil {
		p = starting(agentexec.ProcessStart{Agent: "claude", Stdin: discardControlWriter{}, Born: time.Now()})
	}
	return testkit.ClaudeControl{
		Send: p.Control, Started: p.Started,
		Reply: func(id, subtype, message string) {
			p.ControlResponse(agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(id), Subtype: subtype, Error: agentexec.ControlError(message)})
		},
		Pending: p.EditBlocked, // idle otherwise
		Timeout: func(err error) (string, time.Duration) {
			if timeout, ok := errors.AsType[*ControlTimeoutError](err); ok {
				return timeout.Waited()
			}
			return "", 0
		},
	}
}

func TestAssistantControlWriteFailure(t *testing.T) {
	testkit.CheckClaudeControlWriteFailure(t, newTestClaudeControl)
}

func TestAssistantControlCancellationWhileStdinBlocked(t *testing.T) {
	testkit.CheckClaudeControlCancellationWhileStdinBlocked(t, newTestClaudeControl)
}

func TestAssistantControlCancellationAndLateResponses(t *testing.T) {
	testkit.CheckClaudeControlCancellationAndLateResponses(t, newTestClaudeControl, &controlLines{}, waitForControl)
}

func TestAssistantControlMCPDeadlines(t *testing.T) {
	testkit.CheckClaudeControlMCPDeadlines(t, newTestClaudeControl, map[string]time.Duration{
		"mcp_status": mcpcatalog.DefaultClaudeStartupWait, "mcp_reconnect": mcpcatalog.DefaultClaudeReloadWait,
	})
}
