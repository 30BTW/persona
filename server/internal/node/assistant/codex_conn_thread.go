package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

func CodexRoutineScope(e modelswitch.Execution, mode string) string {
	return nodekit.CodexRoutineScope(codex.ModeIsReadOnly(mode), e.Strict, e.Source.Role, e.Source.Routine)
}

// Opened takes in what the app-server answered about the thread it opened. named: the thread is new, so its name is ours to set.
func (c *CodexConn) Opened(thread string, permissions codex.ThreadPermissions, policy nodekit.CodexPolicy, effort, model, tier string, named bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.permissions, c.policy = permissions, policy
	c.threadID, c.configuredEffort, c.speedModel, c.serviceTier = thread, effort, model, tier
	if named {
		c.title = nodekit.NewCodexThreadTitle(thread, c.Call)
	}
}

// OpenAssistantThread gives a writer outside this node's runner table a brief chance to exit.
// A retry here only opens the thread. The assistant has not sent any user input.
func (c *CodexConn) OpenAssistantThread(ctx context.Context, method string, params map[string]any, out any) error {
	err := c.Call(ctx, method, params, out)
	if method != "thread/resume" || c.p.StartedWith().Agent != "codex" {
		return err
	}
	return nodekit.RetryCodexResume(ctx, err, codexdaemon.WriterBusy, func(retry context.Context) error {
		return c.Call(retry, method, params, out)
	})
}

// A native queue can start the next turn without a Persona turn/start.
// Set its policy before recording a pick, never by steering or answering a card.
func (c *CodexConn) SetAssistantPermission(ctx context.Context, mode, effort, model string) error {
	c.mu.Lock()
	thread, prior := c.threadID, c.permissions
	active := c.turnID != "" || len(c.asks) > 0
	closed := c.closed
	c.mu.Unlock()
	if closed || prior.Uncertain() && mode != proto.ModeDefault {
		return CodexPermissionUnavailable(ctx)
	}
	if !prior.Supported() {
		// Only an idle process before its first handshake can receive launch settings.
		if mode != "" && (prior.Revision() != 0 || active) {
			return CodexPermissionUnavailable(ctx)
		}
		return nil
	}
	if thread == "" || prior.Mode() == "" || effort == modelpool.EffortAuto {
		return CodexPermissionUnavailable(ctx)
	}
	if mode != "" && !codex.UnmanagedPermissions(ctx, c.Call) {
		c.mu.Lock()
		c.permissions.Disable()
		c.mu.Unlock()
		return CodexPermissionUnavailable(ctx)
	}
	c.mu.Lock()
	if c.closed || c.threadID != thread {
		c.mu.Unlock()
		return CodexPermissionUnavailable(ctx)
	}
	change, ok := c.permissions.Begin(prior, mode, codex.EffortChange(model, effort), c.speedModel, c.configuredEffort, true)
	c.mu.Unlock()
	if !ok {
		return CodexPermissionUnavailable(ctx)
	}
	if !change.Needed() {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, CodexEffortTimeout)
	defer cancel()
	err := change.Update(call, c.Call, thread, c.p.Exited())
	c.mu.Lock()
	defer c.mu.Unlock()
	var rejected *nodekit.CodexError
	refused := errors.As(err, &rejected)
	confirmed := c.permissions.Finish(change, c.threadID == thread && !c.closed, err, refused, c.speedModel, c.configuredEffort)
	if refused && !c.permissions.Uncertain() {
		if rejected.Code == -32601 {
			c.permissions.Disable()
		}
		return Refusal("codex_refused", rejected.Error(), "")
	}
	if !confirmed {
		return CodexSettingsUnknown(ctx)
	}
	return nil
}

func (c *CodexConn) CheckModelEffort(model, effort string) error {
	if effort == "" || effort == modelpool.EffortAuto {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	model = cmp.Or(model, c.speedModel)
	levels := c.models[model].Levels
	if levels == nil {
		return codex.EffortRefusal(codex.EffortLevels, effort)
	}
	return codexstart.CheckEffort(levels, model, effort)
}

// Standing is the thread and turn c is on, whether Codex waits for an answer, and what the thread may do.
func (c *CodexConn) Standing() (thread, turn string, waiting bool, permissions codex.ThreadPermissions) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadID, c.turnID, len(c.asks) != 0, c.permissions
}

// turnAsked drops what an earlier turn proved about the policy, before the next one is asked for.
func (c *CodexConn) turnAsked() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.policy.EndTurn()
}

// turnAccepted: the app-server runs the turn asked for, unless it already said that one ended.
func (c *CodexConn) turnAccepted(thread, turn, status, mode string, params map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if turn != "" && c.endedTurnID != turn {
		c.turnID = turn
		c.policy.StartTurn(thread, turn, status, mode, params)
	}
}

// Interrupt stops the running turn; the process and its thread stay for the next message. The turn's commands go
// too: turn/interrupt leaves a running command behind as a background terminal (a `sleep 120` kept running), so
// they are cleaned up like Claude's are when its process is killed.
func (c *CodexConn) Interrupt(ctx context.Context) error {
	c.mu.Lock()
	thread, turn := c.threadID, c.turnID
	c.mu.Unlock()
	if thread == "" {
		return nil
	}
	if turn != "" {
		if err := c.Call(ctx, "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn}, nil); err != nil {
			return err
		}
	}
	return c.CleanBackgroundTerminals(ctx)
}

// CleanBackgroundTerminals asks Codex to stop PTY-hosted background terminals. The response acknowledges that
// Codex queued the operation. Discard lists from before or during the RPC and keep the previous inventory until
// a subsequent list observes what is running.
func (c *CodexConn) CleanBackgroundTerminals(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	if thread == "" {
		return nil
	}
	p := c.p
	p.mu.Lock()
	p.tasksCleaning++
	p.invalidateUpdateTasksLocked()
	p.mu.Unlock()
	err := c.Call(ctx, "thread/backgroundTerminals/clean", map[string]any{"threadId": thread}, nil)
	p.mu.Lock()
	p.tasksCleaning--
	p.invalidateUpdateTasksLocked()
	p.mu.Unlock()
	if err != nil {
		p.Connection().AssistantLog("assistant codex %s: clean background terminals: %v", shortID(thread), err)
	}
	return err
}

// Compact asks Codex to compact the thread (the user's compaction, assistant_compact.go); it reports the end with
// thread/compacted or a contextCompaction item, or a turn that ends without one.
func (c *CodexConn) Compact(ctx context.Context) error {
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	return c.Call(ctx, "thread/compact/start", map[string]any{"threadId": thread}, nil)
}

// ReadBackgroundTasks requires the app-server to return an explicit terminal inventory.
func (c *CodexConn) ReadBackgroundTasks(ctx context.Context) ([]string, error) {
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	return nodekit.CodexBackgroundTasks(ctx, thread, c.Call)
}

// ThreadTitle is the name of a thread c created, nil for one it resumed.
func (c *CodexConn) ThreadTitle() *nodekit.CodexThreadTitle {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.title
}

// CodexCompactionEnded ends the compaction p ran and says whether someone asked for it.
func (p *Process) CodexCompactionEnded() (asked bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	asked = p.manual
	p.manual, p.compacting = false, false
	return asked
}
