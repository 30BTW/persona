package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/wireids"
)

// writeInput writes in as a user message with a new id (a held one: its own) and remembers it until Claude says what became of it. It is
// remembered before it is written: Claude Code says it queued it within a millisecond (measured on 2.1.322), and the
// reader drops a lifecycle line of an id it does not know. A message whose write failed is forgotten again.
func (p *Process) writeInput(in agentexec.ProcessInput) error {
	in.Queued, in.At = false, time.Now()
	in.ID, in.Turn = in.Turn.MessageID(agentutil.NewUUID())
	in.DeliveryID = cmp.Or(in.DeliveryID, wireids.ClientMsgID(in.ID))
	if in.BeforeWrite != nil {
		if err := in.BeforeWrite(); err != nil {
			return err
		}
	}
	message := map[string]any{"type": "user", "uuid": string(in.ID),
		"message": map[string]any{"role": "user", "content": in.Content}}
	line, _ := json.Marshal(message)
	if p.start.InputJournal != "" && in.RecoverID != "" {
		message["client_msg_id"], message["sent_at"] = string(in.RecoverID), in.At
		if !in.HubAt.IsZero() {
			message["hub_input_at"] = in.HubAt
		}
		owned, _ := json.Marshal(message)
		if err := tuisubmit.AcceptBridgeInput(p.start.InputJournal, owned, p.start.InputLaunch); err == nil {
			line = owned
		} // else it goes in untracked, and its receipt stays unconfirmed
	}
	p.mu.Lock()
	p.written = slices.DeleteFunc(p.written, func(w agentexec.ProcessInput) bool { return !w.Queued && time.Since(w.At) > InputKeep })
	p.written = append(p.written, in)
	p.mu.Unlock()
	if err := p.Write(line); err != nil {
		p.mu.Lock()
		p.written = slices.DeleteFunc(p.written, func(w agentexec.ProcessInput) bool { return w.ID == in.ID })
		p.mu.Unlock()
		tuisubmit.ReleaseInput(p.start.InputJournal, line)
		return err
	}
	return nil
}

// CommandLifecycle applies a command_lifecycle line: queued marks the message as waiting, any later state forgets
// it, and started makes the process busy, also for a message it no longer knows (one written over
// assistantInputKeep ago): a turn starts either way. True when the queue or busy changed.
func (p *Process) CommandLifecycle(id, state string) bool {
	if id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lifecycle = true
	was := false
	if i := slices.IndexFunc(p.written, func(w agentexec.ProcessInput) bool { return string(w.ID) == id }); i >= 0 {
		if p.written[i].Supervision && state == "cancelled" {
			p.supervisionDecisions.Reset()
		}
		if state == "queued" {
			changed := !p.written[i].Queued
			p.written[i].Queued = true
			return changed
		}
		was = p.written[i].Queued
		p.written = slices.Delete(p.written, i, i+1)
	}
	if state == "started" && !p.busy {
		// A message queued behind a turn starts its own once that turn's result cleared busy (measured on 2.1.322:
		// started 3 ms after the result, the model's first token seconds later). Its turn is under way from here: the
		// next result ends it, and one taken into a turn still running finds busy set already.
		p.busy, p.lastActive = true, time.Now()
		return true
	}
	return was
}

// TurnStarted is the report of the turn Claude Code starts message id in (nodeproto.EventSessionTurn), made before
// commandLifecycle makes the process busy, so no list shows that turn before the manager has the report. Which turn
// it is the reader's order says (p.turns), not when the message was written.
func (p *Process) TurnStarted(id string) runtimeextras.TurnReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	var in agentexec.ProcessInput
	if i := slices.IndexFunc(p.written, func(w agentexec.ProcessInput) bool { return string(w.ID) == id }); i >= 0 {
		in = p.written[i]
	}
	return p.turns.Started(p.id, in.Turn)
}

// queuedLocked is what waits, in order (p.mu held).
func (p *Process) queuedLocked() []agentexec.ProcessInput {
	var out []agentexec.ProcessInput
	for _, w := range p.written {
		if w.Queued {
			out = append(out, w)
		}
	}
	return out
}

func (p *Process) Queued() []agentexec.ProcessInput {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.queuedLocked()
}

func (p *Process) OwnerInputs() []tuisubmit.OwnerInput {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ownerInputsLocked()
}

// SupervisionInputs are the manager's supervision messages p has said nothing final of yet.
func (p *Process) SupervisionInputs() (waiting []agentexec.ProcessInput) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, w := range p.written {
		if w.Supervision {
			waiting = append(waiting, w)
		}
	}
	return waiting
}

// ownerInputsLocked is what the owner's apps sent an interactive Claude Code (p.mu held); nil for any other process.
func (p *Process) ownerInputsLocked() (out []tuisubmit.OwnerInput) {
	for _, w := range p.written {
		if p.start.TUI && p.tuiNote == "" && w.RecoverID != "" {
			out = append(out, tuisubmit.NewOwnerInput(string(w.ID), string(w.RecoverID), w.Text, w.Images, w.MidTurn))
		}
	}
	return out
}

// BridgeWaits notes the messages the bridge has not typed yet and forgets the one it took back, whose delivery ID it returns.
func (p *Process) BridgeWaits(waiting []string, withdrawn string) (back string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waiting = waiting
	if i := slices.IndexFunc(p.written, func(w agentexec.ProcessInput) bool { return string(w.ID) == withdrawn }); i >= 0 {
		back = string(p.written[i].RecoverID)
		p.written = slices.Delete(p.written, i, i+1)
	}
	return back
}

// CancelQueued drops a waiting message from claude's queue: false when it was not waiting any more.
func (p *Process) CancelQueued(ctx context.Context, id string) (bool, error) {
	raw, err := p.ControlAnswer(ctx, map[string]any{"subtype": "cancel_async_message", "message_uuid": id})
	cancelled, err := CancellationResult(raw, err)
	if cancelled {
		p.CommandLifecycle(id, "cancelled") // its own line follows; the list should not show it meanwhile
	}
	return cancelled, err
}

// writeQueuedAgain writes a cancelled message again, at the end of the queue. The turn may have ended meanwhile: it
// then starts the next one, as any message to an idle conversation does.
func (p *Process) writeQueuedAgain(w agentexec.ProcessInput) error {
	p.mu.Lock()
	wasBusy := p.busy
	p.busy = true
	if !wasBusy {
		p.Printed() // The rewrite starts a new turn when the conversation is idle.
	}
	p.lastActive = time.Now()
	p.mu.Unlock()
	if err := p.writeInput(w); err != nil {
		p.mu.Lock()
		if !wasBusy {
			p.busy = false
		}
		p.mu.Unlock()
		return err
	}
	return nil
}
