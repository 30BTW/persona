package hub

import (
	"sync"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

var hubCutoverRegistry, hubCutoverPolicy = installupgrade.HubMigrationRegistry, installupgrade.PublishedHubPolicy
var hubCutoverCompatibility = db.CurrentCompatibility

var publishedManagerPredecessor func() int64 // optional handover fixture
var managerPredecessor = sync.OnceValues(func() (int64, error) {
	return installupgrade.ManagerPredecessor(installupgrade.PublishedHubPolicy())
})

// The Hub restarts its child or service-bound Manager during a controlled switch. Its authenticated
// hello comes after the Manager opens its stores, even when it has no Nodes to reconnect.
func (h *Hub) builtinManagerReady(version string) bool {
	if !h.cfg.Assistant.StartsBuiltin() && !h.cfg.Assistant.ServiceBound() {
		return true
	}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[busAssistant]
	return c != nil && c.presence.Version == version
}

func loadStartupConfig(controlled *update.Pending) (*Config, error) {
	if controlled != nil {
		return runningHubConfig()
	}
	return LoadConfig()
}
