package node

import (
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// assistantControlUnconfirmed keeps transport failures distinguishable from Claude's explicit refusal,
// while preserving the coded error through RPC. A failed initial launch can still use its startup retries.
type assistantControlUnconfirmed struct {
	error
	cause error
}

func (e *assistantControlUnconfirmed) Unwrap() []error { return []error{e.error, e.cause} }

var preparationSpent = nodekit.PreparationSpent
