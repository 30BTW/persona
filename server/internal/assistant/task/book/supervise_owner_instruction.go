package book

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Keep the latest verified owner message per linked session and whether a later Persona assignment covered it.
// The supervisor reviews outstanding instructions alongside the task's other evidence.
const OwnerInstructionExcerptMax = 200

// OwnerInstruction is the short, verified excerpt of an owner's message to one Agent session.
type OwnerInstruction struct {
	At          time.Time `json:"at"`     // display only; never ordered against an assignment
	Source      string    `json:"source"` // app or terminal
	ClientMsgID string    `json:"client_msg_id,omitempty"`
	Excerpt     string    `json:"excerpt"`
	// NeedsReport is an explicit causal marker: a later Persona assignment clears it, while a later owner message sets
	// it again. It deliberately does not compare clocks from the hub and the linked node.
	NeedsReport bool `json:"needs_report,omitempty"`
}

// OwnerSessionWork keeps the latest instruction and Persona assignment for one linked session.
type OwnerSessionWork struct {
	MachineID   string            `json:"machine_id"`
	SessionID   string            `json:"session_id"`
	AssignedAt  time.Time         `json:"assigned_at,omitzero"`
	Instruction *OwnerInstruction `json:"instruction,omitempty"`
}

func (v *Supervision) OwnerSessionWork(machine, session string) *OwnerSessionWork {
	for i := range v.OwnerWork {
		if v.OwnerWork[i].MachineID == machine && v.OwnerWork[i].SessionID == session {
			return &v.OwnerWork[i]
		}
	}
	return nil
}

func (v *Supervision) RecordOwnerInstruction(machine, session, source, clientMsgID, text string, at time.Time) bool {
	excerpt := textfmt.Clip(textfmt.OneLine(strings.TrimSpace(text)), OwnerInstructionExcerptMax)
	if machine == "" || session == "" || excerpt == "" || at.IsZero() {
		return false
	}
	// Only the owner's own app proves they wrote it. The Agent-message route is open to every full device, so what
	// comes through it is usually another Agent's message; an older hub's "terminal" says only that it came through
	// that route, which cannot be told from an Agent's either (#22055).
	if source != assistantwire.OwnerInputApp {
		return false
	}
	at = at.UTC()
	work := v.OwnerSessionWork(machine, session)
	if work == nil {
		v.OwnerWork = append(v.OwnerWork, OwnerSessionWork{MachineID: machine, SessionID: session})
		work = &v.OwnerWork[len(v.OwnerWork)-1]
	}
	// A stable message id proves a redelivery; without one, the exact same timestamp and content do. This dedupe never
	// orders an instruction against an assignment.
	if work.Instruction != nil && work.Instruction.Source == source && work.Instruction.ClientMsgID == clientMsgID &&
		work.Instruction.Excerpt == excerpt && (clientMsgID != "" || work.Instruction.At.Equal(at)) {
		return false
	}
	work.Instruction = &OwnerInstruction{At: at, Source: source, ClientMsgID: clientMsgID, Excerpt: excerpt, NeedsReport: true}
	return true
}

func (v *Supervision) RecordAssignment(machine, session string, at time.Time) bool {
	if machine == "" || session == "" || at.IsZero() {
		return false
	}
	at = at.UTC()
	work := v.OwnerSessionWork(machine, session)
	if work == nil {
		v.OwnerWork = append(v.OwnerWork, OwnerSessionWork{MachineID: machine, SessionID: session, AssignedAt: at})
		return true
	}
	if !work.AssignedAt.IsZero() && !at.After(work.AssignedAt) {
		return false
	}
	work.AssignedAt = at
	if work.Instruction != nil {
		work.Instruction.NeedsReport = false
	}
	return true
}

func (v *Supervision) RecordAssignments(agents []TodoAgent, at time.Time) bool {
	changed := false
	for _, a := range agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		changed = v.RecordAssignment(a.MachineID, a.SessionID, at) || changed
	}
	return changed
}

// UnconfirmedOwnerInstructions counts linked sessions with an instruction outside the last assignment.
func (v *Supervision) UnconfirmedOwnerInstructions(agents []TodoAgent) int {
	if v == nil {
		return 0
	}
	count := 0
	for _, a := range agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		work := v.OwnerSessionWork(a.MachineID, a.SessionID)
		if work != nil && work.Instruction != nil && work.Instruction.NeedsReport {
			count++
		}
	}
	return count
}
