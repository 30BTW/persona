package hub

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

type (
	preflightResult  = updateprogram.PreflightResult
	upgradeRequester = updateprogram.Requester
)

func upgradeRequestedBy(ctx context.Context) upgradeRequester {
	c := requestClientOf(ctx)
	version, build, _ := strings.Cut(c.Version, "+")
	if c.Build > 0 {
		build = strconv.FormatInt(c.Build, 10)
	}
	return updateprogram.NewRequester(principalOf(ctx).ID, assistantwire.ClientApp{
		Platform: updateprogram.ClientAppPlatform(c.Platform), Channel: updateprogram.ClientAppChannel(c.Channel),
		Version: updateprogram.VersionToken(version), Build: updateprogram.VersionToken(build),
		ClientProtocol: c.ClientProtocol, MinHubProtocol: c.MinHubProtocol,
	})
}

func (h *Hub) upgradeDeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	if h.store == nil {
		return nil, nil
	}
	tokens, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return nil, err
	}
	return installupgrade.RegisteredDevices(tokens, now), nil
}

// Snapshot implements updateprogram.ClientInventory.
func (h *Hub) Snapshot(ctx context.Context, now time.Time) (map[string]assistantwire.ClientApp, bool) {
	return h.clientAppSnapshot(ctx, now)
}

// DeviceNames implements updateprogram.ClientInventory.
func (h *Hub) DeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	return h.upgradeDeviceNames(ctx, now)
}

// IsRevoked implements updateprogram.ClientInventory.
func (h *Hub) IsRevoked(id string) bool { return h.devtok.devices.Revoked(id) }

// LiveClients implements updateprogram.ClientInventory.
func (h *Hub) LiveClients() []updateprogram.LiveClient {
	h.mu.Lock()
	out := make([]updateprogram.LiveClient, 0, len(h.clients))
	for c := range h.clients {
		if c.role == roleFull || c.role == roleAnswer {
			c.mu.Lock()
			meta := c.meta
			c.mu.Unlock()
			app, _ := clientAppOf(meta) // empty without a usable version; the client is judged all the same
			app.Platform, app.Channel = updateprogram.ClientAppPlatform(meta.Platform), updateprogram.ClientAppChannel(meta.Channel)
			app.ClientProtocol, app.MinHubProtocol = max(0, meta.ClientProtocol), max(0, meta.MinHubProtocol)
			out = append(out, updateprogram.LiveClient{ID: c.device, Role: c.role, App: app})
		}
	}
	h.mu.Unlock()
	return out
}

// layerInputs gathers what the status layers merge: the online managers' switch objects and the computers' deploy
// states. It takes the roster's and the machine list's own locks, so no update lock may be held when it is called.
func (h *Hub) layerInputs() ([]updatelayers.ManagerInput, []updatelayers.NodeInput) {
	var managers []updatelayers.ManagerInput
	for _, p := range h.busRoster() {
		if p.Role != bus.RoleManager {
			continue
		}
		managers = append(managers, updatelayers.NewManagerInput(p.ID, p.Name, true, p.Switch))
	}
	var nodes []updatelayers.NodeInput
	for _, m := range h.machineList() {
		nodes = append(nodes, updatelayers.NewNodeInput(m.ID, m.Name, m.DeployPhase, m.LegacyRunners))
	}
	return managers, nodes
}

func controlledDatabaseTarget(cfg *Config, part string) (backup.Target, error) {
	return updateprogram.ControlledDatabaseTarget(cfg.DatabaseURL, cfg.dir, updateConfig(cfg).Topology(), part)
}
