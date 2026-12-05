package extmgr

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// A plugin may take over one of the hub's own connectors while it moves out of the hub (connector.MigratableConnectors:
// Feishu through the Lark extension, docs/plans/plan-extensions.md "Step 3"). The id stays (the knowledge base's chats
// lark-<feed>, the inbox's source and mutes, Settings › Connectors all go by it): while the plugin's connector is
// registered the hub's own is out of the registry, and the hub's own loops for it stand down (h.migrated holds it);
// when the plugin is switched off or removed, the hub's comes back.

// yieldOwnConnector takes the hub's own connector id out of the registry for a plugin's (a migratable id only).
func (h *Manager) yieldOwnConnector(id string) {
	if !slices.Contains(connector.MigratableConnectors, id) {
		return
	}
	own := h.connectors.Get(id)
	if own == nil {
		return
	}
	if _, isExtension := own.(*proc.Conn); isExtension {
		return
	}
	h.migrated.Store(id, own)
	h.connectors.Remove(id)
	h.logf("connector %s: a plugin takes it over", id)
}

// restoreOwnConnector puts the hub's own connector id back (the plugin's is gone, or could not be added).
func (h *Manager) restoreOwnConnector(id string) {
	v, ok := h.migrated.LoadAndDelete(id)
	if !ok || h.connectors.Get(id) != nil {
		return
	}
	own := v.(connector.Connector)
	if r, ok := own.(interface{ Reload() }); ok {
		r.Reload() // the plugin's may have signed in or out under the same id
	}
	cs, readErr := h.readConnectorSettings(context.Background())
	if readErr != nil {
		h.logf("connectors: settings: %v", readErr)
	}
	h.connectors.StartOff(id)
	if err := h.addConnector(own); err != nil {
		h.logf("connector %s: back to the hub's own: %v", id, err)
		return
	}
	// The user's switches and settings as they are now (changed while the plugin's held the id), and GitHub's source.
	h.restoreConnectorPreferences(own, cs, readErr, h.connectorChange(id))
	if id == "github" {
		h.restoreGitHubSource(context.Background())
	}
	h.logf("connector %s: back to the hub's own", id)
}

// removeExtensionConnector takes a plugin's connector out, and gives a migratable id back to the hub.
func (h *Manager) removeExtensionConnector(id string) {
	ch := h.connectorChange(id)
	ch.mu.Lock()
	// The Messages package -> built-in rollback is the reverse of the forward atomic hand-off: the package
	// proc.Conn stays registered and applyIMessage (below, after this lock is released) Replace's it with the
	// module Remote in one registry lock. Removing the package connector here first would open a window where
	// concurrent All/Get readers observe zero imessage connectors (#16271, T16271-5 Round-1 finding).
	atomicIMessageRollback := id == imessagewire.ID && h.imessageRollbackRestoresBuiltin()
	h.removeExtensionConnectorLocked(id, atomicIMessageRollback)
	ch.mu.Unlock()
	if id == imessagewire.ID {
		// The package's Messages connector is gone (removed, rolled back or replaced): re-run the Messages
		// reconciliation after releasing the connector lock. For the restorable rollback it performs the atomic
		// proc.Conn -> Remote swap; when an installed row still owns the id the provider branch stands down.
		h.applyIMessage()
	}
}

// removeExtensionConnectorLocked is the body of removeExtensionConnector; the caller holds connectorChange(id).mu.
// atomicIMessageRollback is true only for the imessage package -> built-in rollback whose module Remote is restored
// atomically by applyIMessage: the incumbent package connector is left in the registry for that Replace instead of
// being removed here.
func (h *Manager) removeExtensionConnectorLocked(id string, atomicIMessageRollback bool) {
	if id == "github" {
		h.clearGitHubExtToken()
	}
	if id == imessagewire.ID {
		ch := h.connectorChange(id) // the caller already holds ch.mu
		if atomicIMessageRollback {
			// The departing package conn is still registered but its runtime owner was deleted from ps.byID, so the
			// regime is Outgoing: derive E=false and force the id off before applyIMessage atomically Replaces it
			// with the module Remote. The built-in branch's deferred reconcile then restores the recorded G.
			h.applyIMessageHoldLocked(context.Background(), ch, nil)
			return
		}
		h.connectors.Remove(id)
		// The id is empty: record regime None so the content gate closes immediately (C fails on the Package
		// record), before restoreOwnConnector / the applyIMessage tail run.
		h.applyIMessageHoldLocked(context.Background(), ch, nil)
		h.restoreOwnConnector(id)
		return
	}
	if atomicIMessageRollback {
		return
	}
	h.connectors.Remove(id)
	h.restoreOwnConnector(id)
}

// hasOwnConnector says whether the hub has a connector of its own with id (running, or set aside for a plugin's).
func (h *Manager) hasOwnConnector(id string) bool {
	if _, ok := h.migrated.Load(id); ok {
		return true
	}
	c := h.connectors.Get(id)
	if c == nil {
		return false
	}
	_, isExtension := c.(*proc.Conn)
	return !isExtension
}
