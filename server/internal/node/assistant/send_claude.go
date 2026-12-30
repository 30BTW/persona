package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// StartWait is how long a message that started a fresh process waits for its first output before it counts as sent. A
// launcher that fails (the shell could not cd, claude is not on PATH) exits well within it.
const StartWait = 8 * time.Second

// StartTries is how often a message starts its process again when the launcher's command is missing for a moment, and
// how long it waits before each. The zero StartTries is the usual one: Claude Code's auto-updater moves the old install
// away about 2.5 s before the new one is there (#2581).
type StartTries struct {
	again int
	delay time.Duration
}

// NewStartTries has a message start its process again up to again times, delay apart.
func NewStartTries(again int, delay time.Duration) StartTries {
	return StartTries{again: again, delay: delay}
}

func (s StartTries) orUsual() StartTries {
	if s == (StartTries{}) {
		return StartTries{again: 3, delay: 2 * time.Second}
	}
	return s
}

// ClaudeEffects is what a message to Claude Code changes outside its process while it goes in, as CodexEffects is for Codex.
type ClaudeEffects interface {
	// TurnBegins forgets how the last turn of p's conversation failed, before the next one can.
	TurnBegins(p *Process)
	// Reordered: messages that waited in p's queue moved behind this one, or may have been lost on the way.
	Reordered(p *Process)
	// Written: Claude Code has the message, since at. joined: a turn ran already, so it waits for that or joins it.
	Written(ctx context.Context, p *Process, at time.Time, joined bool)
}

// claudeCarrier is a conversation the bound process runs over Claude Code's pipe. The request keeps it through every
// process it starts for the message.
type claudeCarrier struct {
	effects      ClaudeEffects
	trace        string // names the send in the runner's records
	execution    modelswitch.Execution
	chain        *Recovery
	fromRecovery bool
	in           agentexec.ProcessInput

	urgent  bool   // it goes ahead of the messages that wait
	journal string // keeps those it passes until their outcome is known

	tries StartTries
	tried int
	fresh bool  // the bound process was started for this message
	unset error // why the settings of this try are not confirmed, nil when they are
}

// ThroughClaude has the request's message go to the Claude Code it is bound to, for execution. chain is the recovery
// that sends it, nil for none; urgent: it goes ahead of the messages that wait, which
// journal keeps until their outcome is known.
func (t *Target) ThroughClaude(effects ClaudeEffects, trace string, execution modelswitch.Execution, chain *Recovery, fromRecovery bool, in agentexec.ProcessInput, urgent bool, journal string, tries StartTries) {
	t.in.carrier = &claudeCarrier{effects: effects, trace: trace, execution: execution, chain: chain, fromRecovery: fromRecovery, in: in, urgent: urgent, journal: journal, tries: tries.orUsual()}
}

// Tries is the next try of the message. fresh: the process the request goes on with was started for it. unset is why the
// settings it asked for are not confirmed there: the try fails with that, and nothing of the message is written.
func (t Target) Tries(fresh bool, unset error) {
	c := t.in.carrier.(*claudeCarrier)
	c.tried++
	c.fresh, c.unset = fresh, unset
}

func (c *claudeCarrier) send(ctx context.Context, t Target, _ agentexec.SendRequest) (none agentexec.SendAnswer, err error) {
	p, effects := t.bound.ref.p, c.effects
	timing := telemetry.NodeSendOf(ctx)
	joined := p.beginClaudeTurn(c.trace, c.execution, c.chain, c.fromRecovery)
	c.in.MidTurn = joined
	effects.TurnBegins(p)
	err = c.unset
	if err == nil {
		at := time.Now()
		if c.urgent && joined {
			var reordered bool
			if reordered, err = p.writeUrgent(ctx, c.in, c.journal); reordered {
				effects.Reordered(p)
			}
			if err = UrgentRefused(err); err != nil {
				return none, unplacedUrgent{err}
			}
		} else {
			err = p.writeInput(c.in) // a new id each try: a process that died may have written the last one down
		}
		_, c.in.Turn = c.in.Turn.MessageID("") // a held message's own id is for the first write only
		if err == nil {
			effects.Written(ctx, p, at, joined)
		}
		timing.Mark("input_written", err == nil)
	}
	if err = c.came(p, timing, err); err != nil {
		return none, err
	}
	if joined {
		return agentexec.SendAnswer{Outcome: agentexec.SendQueued}, nil
	}
	return agentexec.SendAnswer{Outcome: agentexec.SendDelivered}, nil
}

// came is what became of a try whose write ended with err: for a process started for the message, whether it came up.
func (c *claudeCarrier) came(p *Process, timing telemetry.NodeSendTiming, err error) error {
	switch {
	case !c.fresh:
		return err
	case err != nil && c.controlTimedOut():
		return fmt.Errorf("%s: %w", i18n.T(i18n.Default, "node-assistant-start.not_delivered"), err)
	case err != nil:
		return p.StartFailure() // it is gone already: say why, not that the pipe is closed (#2581)
	}
	if err := p.AwaitStart(StartWait); err != nil {
		timing.Mark("start_failed", false)
		return err
	}
	select {
	case <-p.FirstLine():
		timing.Mark("process_ready", true)
	default:
		timing.Mark("start_wait_elapsed", true) // AwaitStart's timeout is not observed readiness
	}
	return nil
}

func (c *claudeCarrier) controlTimedOut() bool {
	var timeout *ControlTimeoutError
	return errors.As(c.unset, &timeout)
}

// Restart is how a message goes on after the process started for it did not come up. The zero Restart is that it does not:
// the failure is the message's answer.
type Restart struct {
	unanchored, resumed, again bool
	wait                       time.Duration
}

// Unanchored: once more without the anchor the round started from, which this Claude Code refused.
func (r Restart) Unanchored() bool { return r.unanchored }

// Resumed: Claude Code has a conversation of this id already, so the next start goes on with it. It is the last.
func (r Restart) Resumed() bool { return r.resumed }

// Over: no other start.
func (r Restart) Over() bool { return !r.unanchored && !r.resumed && !r.again }

// Wait is how long to wait before it.
func (r Restart) Wait() time.Duration { return r.wait }

// RestartAfter is how the message goes on once a try failed in a process started for it. anchored: that process went back
// to an anchor. resumable, nil when the conversation may not go on from a transcript, says whether there is one; it is asked
// only when Claude Code refused the id as taken.
func (t Target) RestartAfter(ctx context.Context, anchored bool, resumable func() bool) Restart {
	c, p := t.in.carrier.(*claudeCarrier), t.bound.ref.p
	if anchored {
		return Restart{unanchored: true}
	}
	if resumable != nil && ctx.Err() == nil && p.start.Agent == "claude" && p.RefusedSessionID() && resumable() {
		c.tries.again = c.tried // the resume is the final start
		return Restart{resumed: true}
	}
	if !p.MissingCommand() && !c.controlTimedOut() || c.tried > c.tries.again {
		return Restart{}
	}
	// The launcher's command was missing, or did not confirm its settings in time.
	return Restart{again: true, wait: c.tries.delay}
}

// Unconfirmed: the last try failed because the process did not confirm its settings in time; tries is how many there were.
func (t Target) Unconfirmed() (tries int, unconfirmed bool) {
	c := t.in.carrier.(*claudeCarrier)
	return c.tried, c.controlTimedOut()
}

// ClaudeMessage is what Claude Code reads of a message: the live context, the note of the tasks that were stopped, the
// skills picked in it, that it came mid-turn (background: the turn's work moves aside for it), its images and wire, the
// words.
func ClaudeMessage(r agentexec.SendRequest, stopped, wire string, skills []assistantskills.Entry, midTurn, background bool) agentexec.MessageContent {
	content := []map[string]any{}
	text := func(s string) { content = append(content, map[string]any{"type": "text", "text": s}) }
	if r.Context != "" {
		text(r.Context)
	}
	if stopped != "" {
		text(stopped)
	}
	if len(skills) > 0 {
		picked := make([]prompts.AssistantSelectedSkill, len(skills))
		for i, e := range skills {
			picked[i] = prompts.AssistantSelectedSkill{Name: e.Name, Path: e.Path, Ref: e.ID}
		}
		text(prompts.RenderAssistantSelectedSkills(picked))
	}
	if midTurn {
		content = append(content, InterjectNote(background))
	}
	for _, img := range r.Images {
		content = append(content, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": img.Mime, "data": img.Data}})
	}
	if strings.TrimSpace(wire) != "" || len(r.Images) == 0 {
		text(wire)
	}
	encoded, _ := json.Marshal(content)
	return encoded
}

// BackgroundForeground moves what p runs in the foreground (Bash commands, subagents) to the background, so that the turn
// reads the message that just went in. Best effort: the message is in Claude Code's queue already.
func (p *Process) BackgroundForeground() {
	go func() {
		err := p.Control(context.Background(), map[string]any{"subtype": "background_tasks"})
		if on := p.Connection(); on == nil {
			return
		} else if err != nil {
			on.AssistantLog("assistant %s: move foreground work to the background for a message: %v", shortID(p.ID()), err)
		} else {
			on.AssistantLog("assistant %s: a message came while it answered: foreground work moved to the background", shortID(p.ID()))
		}
	}()
}
