package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	controlTimeout = 15 * time.Second
	// A cold shell/CLI has not begun servicing controls yet. Keep that preparation
	// bounded independently of the ordinary acknowledgment wait.
	startupTimeout = time.Minute
)

type ControlTimeoutError struct {
	stage string
	wait  time.Duration
}

// Waited is what the request waited for when its time was over, and how long.
func (e *ControlTimeoutError) Waited() (stage string, wait time.Duration) {
	return e.stage, e.wait
}

func (e *ControlTimeoutError) Error() string {
	return i18n.T(i18n.Default, "node-assistant-start."+e.stage, i18n.Args{"wait": e.wait.Round(100 * time.Millisecond).String()})
}

func (e *ControlTimeoutError) Unwrap() error { return context.DeadlineExceeded }

// Control waits for this request's verdict, never treating a successful stdin write as acceptance.
func (p *Process) Control(ctx context.Context, request map[string]any) error {
	_, err := p.ControlAnswer(ctx, request)
	return err
}

// ControlAnswer is control with the answer Claude gave, null when it gave none.
func (p *Process) ControlAnswer(ctx context.Context, request map[string]any) (json.RawMessage, error) {
	started := time.Now()
	baseWait := cmp.Or(p.start.ControlWait, controlTimeout)
	if d, ok := ctx.Deadline(); ok && (request["subtype"] == "mcp_reconnect" || request["subtype"] == "mcp_status") {
		baseWait = max(baseWait, time.Until(d))
	}
	wait := baseWait
	var ready <-chan struct{}
	if !p.HasStarted() && !p.start.Born.IsZero() {
		// Do not wait for stdout before writing: some CLIs emit nothing until
		// they read a request. Stderr from shell plugins is never readiness.
		ready = p.ready
		// A dormant warm spare may legitimately emit nothing until its first
		// request, long after creation. It still gets the ordinary response budget.
		wait = max(baseWait, time.Until(p.start.Born.Add(cmp.Or(p.start.StartupWait, startupTimeout))))
	}
	stage := "control_write_timeout"
	timedOut := func() error {
		if ready != nil {
			p.mu.Lock()
			shellReady := !p.shellReadyAt.IsZero() || proto.IsExternalLauncher(p.start.Launcher)
			p.mu.Unlock()
			stage = "shell_start_timeout"
			if shellReady {
				stage = "assistant_ready_timeout"
			}
		}
		return &ControlTimeoutError{stage: stage, wait: time.Since(started)}
	}
	if err := ctx.Err(); err != nil {
		// A caller deadline that passed before this request names a stage and a wait too (#27938): the bare context
		// error named none. The send's preparation when it used the deadline up, else this request's own stage. A
		// cancellation stays as it is.
		if !errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if spent, ok := nodekit.PreparationSpentOf(ctx); ok {
			return nil, &ControlTimeoutError{stage: "preparation_timeout", wait: spent}
		}
		return nil, timedOut()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	id := fmt.Sprintf("persona-%d", p.reqSeq.Add(1))
	result := make(chan agentexec.ControlResponse, 1)
	p.mu.Lock()
	if p.controls == nil {
		p.controls = map[string]chan agentexec.ControlResponse{}
	}
	p.controls[id] = result
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.controls, id)
		p.mu.Unlock()
	}()
	line, _ := json.Marshal(map[string]any{"type": "control_request", "request_id": id, "request": request})
	// A child that stops reading stdin must not hold the settings RPC past its deadline.
	// The caller retires the process on transport failure, closing stdin and releasing this writer.
	written := make(chan error, 1)
	go func() { written <- p.Write(line) }()
	for {
		select {
		case err := <-written:
			if err != nil {
				return nil, err
			}
			written = nil
			stage = "control_response_timeout"
		case response := <-result:
			if response.Subtype == "success" {
				return json.RawMessage(response.Response), nil
			}
			return nil, Refusal("assistant_control_failed", string(response.Error), "")
		case <-ready:
			ready = nil
			// The assistant is now servicing its protocol. Give this request
			// the full normal response budget, regardless of shell startup time.
			timer.Reset(baseWait)
		case <-timer.C:
			return nil, timedOut()
		case <-ctx.Done():
			// A shorter caller deadline must retain the phase and elapsed wait
			// too; admitAssistant sees ctx.Err and never retries that deadline.
			if ctx.Err() == context.DeadlineExceeded {
				return nil, timedOut()
			}
			return nil, ctx.Err()
		case <-p.exitCh:
			return nil, io.EOF
		}
	}
}

func (p *Process) ControlResponse(response agentexec.ControlResponse) {
	if response.Subtype != "success" && response.Subtype != "error" {
		return
	}
	p.mu.Lock()
	result := p.controls[string(response.RequestID)]
	delete(p.controls, string(response.RequestID))
	p.mu.Unlock()
	if result != nil {
		result <- response
	}
}
