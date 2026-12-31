package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// The manager's calls into the local extension domain (node/localext): this connection's registries, its data folder
// and its path guard, nothing else.
func init() {
	nodeRPC(repositorywire.MethodRepoAdapterInventory, func(n *Node, _ context.Context, _ struct{}) (repositorywire.AdapterInventoryResponse, error) {
		return repositorywire.AdapterInventoryResponse{Adapters: n.repoAdapters.Infos()}, nil
	})
	nodeRPC(repositorywire.MethodRepoAdapterCall, func(n *Node, ctx context.Context, p repositorywire.AdapterCallRequest) (repositorywire.AdapterCallResponse, error) {
		return n.repoAdapters.Call(ctx, p), nil
	})
	nodeRPC(repositorywire.MethodDeliveryGateStatus, func(n *Node, ctx context.Context, p repositorywire.DeliveryEvidenceParams) (repositorywire.DeliveryGateStatusResult, error) {
		return n.deliveryVerifiers.GateStatus(ctx, p)
	})
	nodeRPC(repositorywire.MethodDeliveryCommitExists, func(n *Node, ctx context.Context, p repositorywire.DeliveryEvidenceParams) (repositorywire.DeliveryCommitExistsResult, error) {
		return localext.DeliveryCommitExists(ctx, n.home, n.deliveryCheckout, p)
	})
	nodeRPC(assistantwire.MethodViewMaterialize, func(n *Node, ctx context.Context, p assistantwire.ViewMaterializeRequest) (assistantwire.ViewMaterializeResponse, error) {
		return localext.MaterializeView(ctx, n.dir, p)
	})
}

// deliveryCheckout is this computer's path guard for a task checkout: the real path, or a refusal with its own code.
func (n *Node) deliveryCheckout(path string) (string, error) {
	dir, err := n.realPath(path)
	if err == nil {
		err = n.offLimitsResolved(dir)
	}
	if err != nil {
		return "", sessionexec.DeliveryCheckoutRefusal(err, localpath.ErrOffLimits, errICloud)
	}
	return dir, nil
}
