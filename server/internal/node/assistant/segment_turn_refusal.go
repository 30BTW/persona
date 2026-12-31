package assistant

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	W122InterruptCodeTurnChanged    = "segment_turn_changed"
	W122InterruptCodeTurnUnverified = "segment_turn_unverified"
	W122InterruptCodeConfirmExpired = "segment_confirmation_expired"
	W122InterruptCodeInteraction    = "segment_interaction_pending"
	W122InterruptCodeBackground     = "segment_background_work"
	W122InterruptCodeBusy           = assistantwire.CodeConversationBusy
	W122InterruptCodeUnknown        = "segment_interrupt_unconfirmed"
)

// W122InterruptRefusal is the portable refusal code; the zero value is no
// refusal. It has no exported fields.
type W122InterruptRefusal struct{ code string }

// NewW122InterruptRefusal builds a refusal from its wire code.
func NewW122InterruptRefusal(code string) W122InterruptRefusal {
	return W122InterruptRefusal{code: code}
}

// W122InterruptNoRefusal reports an interrupt that can proceed.
func W122InterruptNoRefusal() W122InterruptRefusal { return W122InterruptRefusal{} }

// W122InterruptTurnChanged reports a turn other than the confirmed one, or none.
func W122InterruptTurnChanged() W122InterruptRefusal {
	return W122InterruptRefusal{W122InterruptCodeTurnChanged}
}

// W122InterruptTurnUnverified reports a turn identity the node cannot confirm.
func W122InterruptTurnUnverified() W122InterruptRefusal {
	return W122InterruptRefusal{W122InterruptCodeTurnUnverified}
}

// W122InterruptConfirmExpired reports a confirmation past its time.
func W122InterruptConfirmExpired() W122InterruptRefusal {
	return W122InterruptRefusal{W122InterruptCodeConfirmExpired}
}

// W122InterruptInteraction reports a turn waiting on an interaction.
func W122InterruptInteraction() W122InterruptRefusal {
	return W122InterruptRefusal{W122InterruptCodeInteraction}
}

// W122InterruptBackground reports a turn with background work running.
func W122InterruptBackground() W122InterruptRefusal {
	return W122InterruptRefusal{W122InterruptCodeBackground}
}

// W122InterruptBusy reports a conversation busy with something else.
func W122InterruptBusy() W122InterruptRefusal {
	return W122InterruptRefusal{W122InterruptCodeBusy}
}

// W122InterruptUnknown reports an interrupt whose outcome could not be confirmed.
func W122InterruptUnknown() W122InterruptRefusal {
	return W122InterruptRefusal{W122InterruptCodeUnknown}
}

// Code returns the wire code.
func (r W122InterruptRefusal) Code() string { return r.code }

// Refused reports whether r refuses the interrupt (any value but none).
func (r W122InterruptRefusal) Refused() bool { return r.code != "" }

// MarshalJSON writes the reason as the wire string.
func (r W122InterruptRefusal) MarshalJSON() ([]byte, error) { return json.Marshal(r.code) }

// W122InterruptRowSubagentRunning reports whether a runtime row has a running
// subagent.
func W122InterruptRowSubagentRunning(row proto.Session) bool {
	return slices.ContainsFunc(row.Subagents, func(s proto.Subagent) bool { return s.Running })
}
