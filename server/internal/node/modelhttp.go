package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// modelhttp.Send sends model.http through this computer. The request implementation and its header/credential rules
// live in the modelhttp package; this registration only binds the RPC method to the node.
func init() {
	nodeRPC(proto.MethodModelHTTP, func(_ *Node, ctx context.Context, params json.RawMessage) (any, error) {
		return modelhttp.Send(ctx, params)
	})
}
