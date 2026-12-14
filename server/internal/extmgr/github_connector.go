package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extmgr/githubport"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/netproxy"
)

// The legacy factory still provides account probes. Only an installation
// managed by the extension registry may own a worker on a standard host.
func (h *Manager) standardGitHub() bool {
	_, ok := builtinext.LookupProgram(githubwire.ID)
	return ok && h.extensions != nil
}

// syncGitHubConnector reconciles the live registry with this manager's published module switch.
// moduleUpdates orders module writes and startup, and the connector lock orders same-ID handoffs and preference edits.
func (h *Manager) syncGitHubConnector() bool {
	if h.ctx == nil || h.ctx.Err() != nil {
		return false
	}
	if h.standardGitHub() {
		reg := h.extensions.reg
		off := !h.modules().On(githubwire.ID)
		if reg == nil || reg.ModuleHeld(githubwire.ID) == off {
			return false
		}
		reg.HoldModule(githubwire.ID, off)
		if !off {
			// A config write invokes the registry's runtime callback synchronously.
			p := reg.SnapshotExact(githubwire.ID)
			if p != nil && h.trustedGitHub(p.Record, p.Full) && h.migrateGitHubConfig(h.ctx, githubwire.ID) {
				return true
			}
		}
		h.extensions.apply(h.ctx, githubwire.ID)
		return true
	}
	ch := h.connectorChange(githubwire.ID)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	factory := githubport.Factory(h.modules())
	if factory == nil {
		if h.githubConnector() == nil {
			return false
		}
		h.connectors.RemoveAndWait(githubwire.ID)
		return true
	}
	if h.connectors.Get(githubwire.ID) != nil {
		return false
	}
	ch.registering.Lock()
	defer ch.registering.Unlock()
	return h.addGitHubConnectorLocked(h.ctx, factory, ch)
}

// addGitHubConnectorLocked fills a vacant slot after a module change or extension handback. The connector's
// preferences must apply before Registry starts it. The caller holds connectorChange(githubwire.ID).mu.
func (h *Manager) addGitHubConnectorLocked(ctx context.Context, factory githubwire.Factory, ch *connectorChange) bool {
	if factory == nil {
		return false
	}
	c := h.newGitHubConnector(ctx, factory)
	cs, readErr := h.readConnectorSettings(ctx)
	if readErr != nil {
		h.logf("connectors: settings: %v", readErr)
	}
	h.connectors.StartOff(githubwire.ID)
	if err := h.addConnector(c); err != nil {
		h.logf("github connector: %v", err)
		return false
	}
	h.restoreConnectorPreferences(c, cs, readErr, ch)
	return true
}

func (h *Manager) newGitHubConnector(ctx context.Context, factory githubwire.Factory) githubwire.Connector {
	var cfg githubwire.Config
	if h.cfg.GitHub != nil {
		cfg = *h.cfg.GitHub
	}
	if _, err := netproxy.Parse(cfg.Proxy); err != nil {
		h.logf("github: %v (every GitHub request fails until it is fixed)", err)
	}
	// Construct with the saved source. Choosing it again through UseMachine would delete the device-flow secret.
	choice, _ := h.githubChoice(ctx)
	cfg.Auth.FromMachine = ""
	var name string
	var fetch githubwire.TokenSource
	if choice.Source == githubwire.SourceMachine && choice.Machine != "" {
		cfg.Auth.FromMachine = choice.Machine
		name, fetch = h.machineName(choice.Machine), h.ghToken(choice.Machine)
	}
	c := factory(cfg, name, fetch)
	c.UseSecrets(h.secretsFor(githubwire.ID))
	return c
}
