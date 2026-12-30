package node

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func init() {
	nodeRPC(nodeproto.MethodWorkspaceScratchPrepare, (*Node).prepareScratchWorkspaceRPC)
}

func (n *Node) prepareScratchWorkspaceRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var req nodeproto.ScratchWorkspaceRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, refusal("invalid_scratch_request", fmt.Sprintf("invalid scratch workspace request: %v", err), nil)
		}
	}
	return n.localWorkspace().PrepareScratch(ctx, localWorkspaceHost{n}, req)
}
