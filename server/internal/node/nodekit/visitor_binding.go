package nodekit

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type visitorBindingKey struct{}

func WithVisitorBinding(ctx context.Context, start string) context.Context {
	return context.WithValue(ctx, visitorBindingKey{}, start)
}

func VisitorBinding(ctx context.Context) string {
	start, _ := ctx.Value(visitorBindingKey{}).(string)
	return start
}

// ConfirmVisitor captures the peer and deadline of this start. A reconnect
// must not transfer a pending challenge to another manager.
func ConfirmVisitor(ctx context.Context, peer *rpc.Peer) func(string) error {
	start := VisitorBinding(ctx)
	if start == "" {
		return nil
	}
	return func(id string) error {
		var kept bool
		if peer == nil || peer.Call(ctx, assistantwire.NodeVisitorBind, assistantwire.VisitorBinding{Start: start, RuntimeID: wireids.SessionID(id)}, &kept) != nil || !kept {
			return ErrVisitorMismatch
		}
		return nil
	}
}
