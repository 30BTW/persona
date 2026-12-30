package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexGrant is what one message to Codex may do, asked for once the thread's settings stand still.
type CodexGrant struct {
	mode     string
	boundary bool // the turn is held to the write boundary
	joins    bool // the message may join a turn that runs
}

func NewCodexGrant(mode string, boundary, joins bool) CodexGrant {
	return CodexGrant{mode: mode, boundary: boundary, joins: joins}
}

// Writes says the mode the turn runs in, and whether the write boundary holds it.
func (g CodexGrant) Writes() (mode string, boundary bool) { return g.mode, g.boundary }

// CodexEffects is what a message to Codex changes outside its process while it goes in. Each method is one step at a fixed
// point of the send and holds the locks it needs only while it runs; where the message goes is never its to say.
type CodexEffects interface {
	// TurnBegins forgets how the last turn of p's conversation failed, before the next one can.
	TurnBegins(p *Process)
	// StageImages stores images where Codex reads them, and gives text the notes on their originals.
	StageImages(p *Process, text string, images []proto.Image) (wire string, paths []string, err error)
	// AdmitTurn checks that c may take a message for execution now, with what thread may do as Codex last said.
	AdmitTurn(ctx context.Context, c *CodexConn, thread string, may codex.ThreadPermissions, execution modelswitch.Execution) (CodexGrant, error)
	// GrantStart is what only a turn of its own needs: its effort, and the roots it may write (nil: no list of them).
	GrantStart(ctx context.Context, c *CodexConn, grant CodexGrant) (effort string, roots json.RawMessage, err error)
	// Enqueued: Codex holds text behind the turn that runs in thread.
	Enqueued(c *CodexConn, thread, text string)
	// Started: Codex runs turn for the message, asked for at at.
	Started(p *Process, at time.Time, turn string)
}

// codexCarrier is a conversation the bound process, an app-server, runs.
type codexCarrier struct {
	effects      CodexEffects
	trace        string // names the send in the runner's records and Codex's queue
	execution    modelswitch.Execution
	chain        *Recovery
	fromRecovery bool
	background   bool
	queue        bool // the sender chose the queue
	answer       bool // it answers what Codex asked, in the turn that asked or a new one: the conversation begins none for it
	skills       []assistantskills.Entry
}

// ThroughCodex has the request's message go to the app-server it is bound to, for execution. chain is the recovery that
// sends it, nil for none; background: no words of the owner's; queue: the sender asked that it waits for its turn.
func (t *Target) ThroughCodex(effects CodexEffects, trace string, execution modelswitch.Execution, chain *Recovery, fromRecovery, background, queue bool, skills []assistantskills.Entry) {
	t.in.carrier = codexCarrier{effects: effects, trace: trace, execution: execution, chain: chain, fromRecovery: fromRecovery, background: background, queue: queue, skills: skills}
}

// AnswersCodex has the request's message go to the app-server it is bound to as the answer to a question of its own.
func (t *Target) AnswersCodex(effects CodexEffects, trace string, queue bool) {
	t.in.carrier = codexCarrier{effects: effects, trace: trace, queue: queue, answer: true}
}

func (c codexCarrier) send(ctx context.Context, t Target, r agentexec.SendRequest) (agentexec.SendAnswer, error) {
	p := t.bound.ref.p
	if c.answer {
		return c.deliver(ctx, p.cx, r)
	}
	p.beginTurn(c.trace, c.execution, c.chain, c.fromRecovery, c.background)
	c.effects.TurnBegins(p)
	answer, err := c.deliver(ctx, p.cx, r)
	if err != nil {
		p.turnNotDelivered()
	}
	return answer, err
}

// deliver starts a turn on an idle thread, or gives the message to the one that runs.
func (c codexCarrier) deliver(ctx context.Context, cx *CodexConn, r agentexec.SendRequest) (none agentexec.SendAnswer, err error) {
	p, effects := cx.p, c.effects
	// Local files: the rollout records their paths, which the app shows as thumbnails (transcript/codex.go).
	wire, paths, err := effects.StageImages(p, r.Text, r.Images)
	if err != nil {
		return none, err
	}
	raw := codexInput(r.Context, wire, c.skills, paths)
	var input []map[string]any
	if err := json.Unmarshal(raw, &input); err != nil {
		return none, err
	}
	native := p.start.Agent == "codex"
	if native {
		defer p.HoldSettings()()
	}
	execution := p.Runs()
	thread, turn, waiting, may := cx.Standing()
	grant, err := effects.AdmitTurn(ctx, cx, thread, may, execution)
	if err != nil {
		return none, err
	}
	if turn != "" {
		// Older Assistant sends omit the choice and merge into the live turn.
		if c.queue || waiting || p.CompactionInProgress() || !grant.joins {
			if err := cx.queueInput(ctx, thread, c.trace, input); err != nil {
				return none, err
			}
			effects.Enqueued(cx, thread, CodexInputTextRaw(raw))
			return agentexec.SendAnswer{Outcome: agentexec.SendQueued}, nil
		}
		err := cx.Call(ctx, "turn/steer", map[string]any{"threadId": thread, "input": input, "expectedTurnId": turn}, nil)
		if err == nil {
			p.Printed()
			return agentexec.SendAnswer{Outcome: agentexec.SendDelivered}, nil
		}
		if !codexdaemon.TurnEnded(err) {
			return none, codexdaemon.SendError(err)
		}
	}
	effort, roots, err := effects.GrantStart(ctx, cx, grant)
	if err != nil {
		return none, err
	}
	if execution.UseEffort {
		effort = execution.Effort
	}
	params, err := codexTurnParams(roots, thread, raw, execution.Model, effort, grant.mode, string(cx.StartedWith().MemDir), execution.IsRouter(), grant.boundary, may)
	if err != nil {
		return none, err
	}
	if native {
		if err := cx.CheckModelEffort(execution.Model, effort); err != nil {
			return none, err
		}
	}
	var res struct {
		Turn struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turn"`
	}
	cx.turnAsked() // no evidence from an earlier turn survives a failed or ambiguous start
	sentAt, err := cx.startTurn(ctx, thread, params, &res)
	if err != nil {
		return none, err
	}
	p.Printed()
	effects.Started(p, sentAt, res.Turn.ID)
	cx.turnAccepted(thread, res.Turn.ID, res.Turn.Status, grant.mode, params)
	return agentexec.SendAnswer{Outcome: agentexec.SendDelivered}, nil
}
