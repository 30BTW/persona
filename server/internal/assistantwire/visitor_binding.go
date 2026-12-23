package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// NodeVisitorBind is sent by the node during guest attestation. A true reply
// means the manager durably claimed RuntimeID before the worker may load tools.
const NodeVisitorBind = "visitor.bind"

type VisitorBinding struct {
	Start     string            `json:"start"`
	RuntimeID wireids.SessionID `json:"runtime_id"`
}
