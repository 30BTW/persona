package assistantwire

import (
	"context"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const MethodShareBindTurn = "sharing.bind_conversation_turn"

// ShareBindTurnParams binds a hub-issued one-time conversation-start proof
// onto the newly created assistant conversation's first human turn.
type ShareBindTurnParams struct {
	Proof               string              `json:"proof"`
	ConversationMachine wireids.MachineID   `json:"conversation_machine_id"`
	ConversationSession wireids.SessionID   `json:"conversation_session_id"`
	ClientMsgID         wireids.ClientMsgID `json:"client_msg_id"`
}

// ShareBindTurnResult carries the minted short-lived turn token and admitted
// owner identity when binding succeeded on the center hub.
type ShareBindTurnResult struct {
	Bound  bool              `json:"bound"`
	Token  string            `json:"token,omitempty"`
	Caller devicewire.Caller `json:"caller,omitempty"`
}

var ShareBindTurnMethod = buswire.Method[ShareBindTurnParams, ShareBindTurnResult]{Name: MethodShareBindTurn}

type shareTurnStartProofKey struct{}

// WithShareTurnStartProof attaches a hub-issued one-time start proof to ctx.
func WithShareTurnStartProof(ctx context.Context, proof string) context.Context {
	return context.WithValue(ctx, shareTurnStartProofKey{}, proof)
}

// ShareTurnStartProofOf reads the hub-issued one-time start proof from ctx.
func ShareTurnStartProofOf(ctx context.Context) string {
	proof, _ := ctx.Value(shareTurnStartProofKey{}).(string)
	return proof
}
