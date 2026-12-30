package node

import (
	"context"
	"errors"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexApprovalOwner also routes connector confirmations through the current
// connection. Reconnecting an approval never retries the tool being approved.
type codexApprovalOwner struct{}

// askCodexOwner asks each retry through the connection that owns the conversation then: a reconnect adopts it.
func (n *Node) askCodexOwner(ctx context.Context, c *nodeassistant.CodexConn, ix proto.Interaction) (proto.Resolution, bool, error) {
	return nodeassistant.AskResumable(ctx, ix, n.keeper() != nil,
		func(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
			return ownerOf(c.Process(), n).askOnce(ctx, ix)
		},
		func(err error) bool { return errors.Is(err, errNodeGone) }, c.Process().Exited())
}
