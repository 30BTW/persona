package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/resident/update"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
)

// bindUpdateService constructs the connection's update owner and binds the
// resident reload's grace control. Node.New and fixtures that build a Node
// without New call it once.
func (n *Node) bindUpdateService() *Node {
	n.updateSvc = update.NewService(n, n.logf)
	n.updateSvc.SetGraceSetter(n.reload)
	return n
}

// SetUpdater is used by the resident's Node factory, never by a stdio node.
func (n *Node) SetUpdater(updater *nodeupdate.Manager) {
	n.updater = updater
	n.updateSvc.SetUpdater(updater)
}

// MachineUID is the identity the idle proof must match.
func (n *Node) MachineUID() string { return n.uid }

// VerifySwitchIdle is the native-source evidence check run after the display merge.
func (n *Node) VerifySwitchIdle(ctx context.Context) bool { return n.verifySwitchIdle(ctx) }

// TriggerBundleUpdate launches the enclosing bundle's updater for a macOS app.
func (n *Node) TriggerBundleUpdate(ctx context.Context, params json.RawMessage) (proto.NodeUpdateTriggerBundleResult, error) {
	return n.handleTriggerBundleUpdate(ctx, params)
}

// AnnouncesHotUpdate reports whether this node hands its sessions over at update exit.
func (n *Node) AnnouncesHotUpdate() bool { return n.announcesHotUpdate() }

// RecordCommit binds the committed update to the runner inventory at commit time.
func (n *Node) RecordCommit(id, target string) error {
	return recordHotCommit(n.dir, id, target, n.Version)
}

// Confirmable reports whether every runner counted by the update is accounted for.
func (n *Node) Confirmable(version string) error { return runnerHandoverConfirmable(version) }

// Confirmed drops the transaction once node.update.confirm succeeds.
func (n *Node) Confirmed(version string) { runnerHandoverConfirmed(version) }

func updateResponseWritten(responseWritten func(string)) func([]byte) {
	return doctor.UpdateResponseWritten(responseWritten)
}
