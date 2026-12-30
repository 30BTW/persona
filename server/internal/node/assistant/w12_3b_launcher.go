// Wave 12-3b local-launcher handshake: a launcher registered as Claude Code
// but run as the computer's own program must answer initialize before the
// first message. The process struct and its mutex stay in the node root; the
// core drives the narrow StartProc port.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref"
)

// AwaitLocalLauncher asks a local launcher's program to initialize. One that
// does not answer is not Claude Code, or its script did not pass the
// arguments on: its process group is stopped and nothing is delivered. An
// exit the send path already has words for, or starts again, is left to it:
// of a resume (a conversation that cannot be resumed says why itself), a
// missing command, a session id still in use.
func (p *Process) AwaitLocalLauncher(ctx context.Context, answerWait, stopWait time.Duration, resume bool, logger *log.Logger) error {
	wait, cancel := context.WithTimeout(ctx, answerWait)
	err := p.Control(wait, map[string]any{"subtype": "initialize"})
	cancel()
	var refused *rpc.Error
	if ctx.Err() == nil && (err == nil || errors.As(err, &refused) && refused.Code == "assistant_control_failed") {
		return nil // it speaks Claude Code's protocol
	}
	if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
		_ = p.StartFailure() // waits for the exit and what it printed
		if resume || p.MissingCommand() || p.RefusedSessionID() || nodekit.MissingFrom(p.start.Launcher, p.stderrLines(), false) != "" {
			return nil
		}
	}
	// Runner-aware stop: it marks p.stopped and sends the runner term/kill
	// request (or stops the direct child group), so a runner-hosted launcher is
	// reaped and its slot released instead of leaving an orphaned interactive
	// child. The external-adapter path below keeps the raw group sweep.
	p.Stop()
	select {
	case <-p.exitCh:
	case <-time.After(stopWait):
		logger.Printf("assistant %s: stopping launcher %s's unanswering program took too long", shortID(p.ID()), p.start.Launcher)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	text := i18n.T(i18n.From(ctx), "node-assistant-start.local_no_answer", i18n.Args{"launcher": p.start.Launcher})
	if lines := p.stderrLines(); len(lines) > 0 {
		text += " " + secretref.MaskFreeText(strings.Join(lines, " | "))
	}
	return localLauncherRefusal(p.start.Launcher, text)
}

// localLauncherRefusal matches the node's refusal envelope: delivered is
// none because nothing was sent, and the launcher is reported for diagnosis.
func localLauncherRefusal(launcher, message string) error {
	data := map[string]any{"delivered": "none", "launcher": launcher}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Message: message, Data: b}
}

// ConfirmExternalInitialize sends an external launcher's initialize request
// within controlTimeout, stops the process group on failure and waits for it
// to exit up to cleanupWait. A canceled parent context takes precedence and
// is mapped through adapterError; a timeout is reported as adapter_timeout;
// any other failure uses the start-failure classifier. A successful answer
// returns nil.
func (p *Process) ConfirmExternalInitialize(ctx context.Context, controlTimeout, cleanupWait time.Duration, adapterError func(error) error, logger *log.Logger) error {
	timeout, cancel := context.WithTimeout(ctx, controlTimeout)
	err := p.Control(timeout, map[string]any{"subtype": "initialize"})
	cancel()
	if err == nil && ctx.Err() == nil {
		return nil
	}
	p.killGroup()
	// The same waiter owns descendant cleanup and private settings. Bound the
	// join; an exhausted budget is unknown cleanup evidence, never a reason to
	// claim the process group is empty.
	select {
	case <-p.exitCh:
	case <-time.After(cleanupWait):
		logger.Printf("assistant %s: external initialization cleanup budget exhausted", shortID(p.ID()))
	}
	if ctx.Err() != nil {
		return adapterError(ctx.Err())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ExternalRefusal(ctx, "adapter_timeout")
	}
	return p.StartFailure()
}
