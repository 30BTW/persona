package syncsucc

import (
	"context"

	"github.com/nwverse/persona/server/internal/capabilitywire"
)

// WireSuccessor presents the generic successor through the lark sync module's contract. The module
// owns the copy/state machine; this package owns the verified runtime, owner rule and lock.
type WireSuccessor struct{ s *Successor }

// NewWire builds the wire adapter.
func NewWire(rt Runtime, extensionID string, missing error) *WireSuccessor {
	return &WireSuccessor{s: New(rt, extensionID, missing)}
}

func (w *WireSuccessor) VerifyToken(ctx context.Context) (capabilitywire.SuccessorID, error) {
	id, err := w.s.VerifyToken(ctx)
	return capabilitywire.SuccessorID(id), err
}

func (w *WireSuccessor) Stop(ctx context.Context) (capabilitywire.Records, error) {
	return w.s.Stop(ctx)
}

func (w *WireSuccessor) Start(ctx context.Context) (capabilitywire.Records, error) {
	return w.s.Start(ctx)
}

func (w *WireSuccessor) Records(ctx context.Context) (capabilitywire.Records, error) {
	return w.s.Records(ctx)
}
