package hub

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

func (p busPresence) offersTaskContracts() bool {
	return p.tasksKernel && slices.Contains(p.Capabilities, assistantwire.CapabilityTaskContracts) &&
		slices.Contains(p.Capabilities, assistantwire.CapabilityTaskReadRoutes)
}

func (p busPresence) offersTaskWrites() bool {
	return p.offersTaskContracts() && slices.Contains(p.Capabilities, assistantwire.CapabilityTaskWriteRoutes)
}

func (p busPresence) offersTaskInbox() bool {
	return p.offersTaskWrites() && slices.Contains(p.Capabilities, assistantwire.CapabilityTaskInbox)
}

func (p busPresence) offersTaskDecisionLater() bool {
	return p.offersTaskWrites() && slices.Contains(p.Capabilities, assistantwire.CapabilityTaskDecisionLater)
}

// offersTaskSearch: the manager's Task list takes `q` (assistantwire.CapabilityTaskSearch).
func (p busPresence) offersTaskSearch() bool {
	return p.offersTaskContracts() && slices.Contains(p.Capabilities, assistantwire.CapabilityTaskSearch)
}

// updateManagerTasksKernel runs while the accepted snapshot's ordering lock is held. Only the current connection
// can change the roster, and it changes only when the manager's advertised support changes.
func (h *Hub) updateManagerTasksKernel(c *busConn, enabled bool) bool {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if c.ident.Role != bus.RoleManager || h.bus.current[c.ident.ID] != c {
		return false
	}
	before := c.presence.offersTaskContracts()
	c.presence.tasksKernel = enabled
	return before != c.presence.offersTaskContracts()
}

// taskContractsFeatures uses the same participants as listManagers. The roster carries each manager's own flag for
// clients addressing a single manager or a selected set.
func (h *Hub) taskContractsFeatures() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	defaultID, err := h.defaultOwnerOrErr(ctx)
	if err != nil {
		return nil
	}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if c := h.bus.current[defaultID]; c == nil || c.ident.Role != bus.RoleManager {
		return nil
	}
	writes, search := true, true
	for _, c := range h.bus.current {
		if c.ident.Role != bus.RoleManager {
			continue
		}
		if !c.presence.offersTaskContracts() {
			return nil
		}
		writes = writes && c.presence.offersTaskWrites()
		search = search && c.presence.offersTaskSearch()
	}
	out := []string{assistantwire.CapabilityTaskContracts}
	if writes {
		out = append(out, assistantwire.CapabilityTaskWriteRoutes)
	}
	// A merged list is searched only when every manager in it searches its own: the hub passes `q` on and filters
	// nothing itself (it has no notes to match).
	if search {
		out = append(out, assistantwire.CapabilityTaskSearch)
	}
	return out
}
