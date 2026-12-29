package hub

import (
	"encoding/json"
	"encoding/json/jsontext"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (c *busConn) listEpoch() *byte {
	if c == nil {
		return nil
	}
	return c.fleetListEpoch.Load()
}

func (h *Hub) withOwnedFleetMachine(c *busConn, mid wireids.MachineID, fn func(*Machine, *byte)) {
	m := h.localMachine(string(mid))
	if m == nil {
		return
	}
	m.fleetListMu.Lock()
	defer m.fleetListMu.Unlock()
	if epoch := c.listEpoch(); h.fleetListOwner(c, m, epoch) {
		fn(m, epoch)
	}
}

func (h *Hub) busFleetSessions(c *busConn, params json.RawMessage) {
	p, rows, err := sessioncache.DecodeFleetList(params)
	h.withOwnedFleetMachine(c, p.MachineID, func(m *Machine, epoch *byte) {
		if err != nil || !h.takeBusFleetSessions(c, m, epoch, p, rows, nil, 0) {
			h.lostFleetList(c, m, epoch, p.MachineID)
		}
	})
}

func (h *Hub) busFleetSessionsPatch(c *busConn, params json.RawMessage) {
	var patch assistantwire.FleetSessionsPatch
	err := json.Unmarshal(params, &patch)
	h.withOwnedFleetMachine(c, patch.MachineID, func(m *Machine, epoch *byte) {
		base := &m.fleetList
		if base.Asked(epoch) {
			return // wait for the whole list already requested
		}
		if err == nil && base.Retold(epoch, patch) {
			h.reported.told.Take(toldHost{h}, m.cfg.ID, c.managerID(), epoch, *patch.TodosTold)()
			return
		}
		if err == nil {
			if full, order, patches := base.Apply(epoch, patch, h.busMaxMessage()-assistantwire.FleetSessionsEnvelopeBytes); full != nil {
				p, rows, err := sessioncache.DecodeFleetList(full)
				if err == nil && rows != nil && h.takeBusFleetSessions(c, m, epoch, p, rows, order, patches) {
					return
				}
			}
		}
		h.lostFleetList(c, m, epoch, patch.MachineID)
	})
}

func (h *Hub) lostFleetList(c *busConn, m *Machine, epoch *byte, mid wireids.MachineID) {
	if m.fleetList.Asked(epoch) {
		m.fleetList.Unknown()
	} else {
		m.fleetList.Lost(epoch, c != nil && c.peer != nil &&
			c.peer.Notify(assistantwire.EventFleetSessionsResync, assistantwire.FleetSessionsResync{MachineID: mid}) == nil)
	}
	h.reported.told.Untell(toldHost{h}, m.cfg.ID)
}

func (h *Hub) busFleetArchived(c *busConn, params json.RawMessage) {
	p, ok := sessioncache.DecodeArchived(params)
	if !ok {
		return
	}
	h.withOwnedFleetMachine(c, p.MachineID, func(m *Machine, epoch *byte) {
		m.takeArchivedList(epoch, c.managerID(), p.Sessions, p.Incomplete)
		h.listCache.RecentStarts().ReconcileListed(m.cfg.ID, p.Sessions)
	})
}

func (h *Hub) busFleetArchivedPatch(c *busConn, params json.RawMessage) {
	patch, err := sessioncache.DecodeArchivedPatch(params)
	h.withOwnedFleetMachine(c, patch.MachineID, func(m *Machine, epoch *byte) {
		if err == nil {
			if applied, asked := m.applyArchivedPatch(epoch, c.managerID(), patch); applied {
				h.listCache.RecentStarts().ReconcileListed(m.cfg.ID, patch.Upsert)
				return
			} else if asked {
				return
			}
		}
		m.lostArchivedPatch(epoch, c != nil && c.peer != nil &&
			c.peer.Notify(assistantwire.EventFleetArchivedResync, assistantwire.FleetArchivedResync{MachineID: patch.MachineID}) == nil)
	})
}

func (h *Hub) fleetListOwner(c *busConn, m *Machine, epoch *byte) bool {
	// An event may have waited for the machine lock after busEvent checked the connection.
	return (epoch == nil || h.busCurrent(c)) && h.ownsMachine(c, m.cfg.ID) == nil
}

// takeBusFleetSessions decodes and takes a whole or rebuilt list. A patch's expected order also validates each
// row's identity before anything is published. A whole list keeps the legacy decoder's acceptance rules.
func (h *Hub) takeBusFleetSessions(c *busConn, m *Machine, epoch *byte, p assistantwire.FleetSessions, rows []jsontext.Value, order []wireids.SessionID, patches int) bool {
	var raws []string
	if rows != nil {
		var err error
		p.Sessions, raws, err = m.lists.Decode(rows)
		if err != nil {
			return false
		}
	}
	if order != nil && !sessioncache.InOrder(p.Sessions, order) {
		return false
	}
	m.fleetList.Take(epoch, p, raws, patches)
	m.archivedOnlyOf(c.managerID())
	taken := h.reported.told.Take(toldHost{h}, m.cfg.ID, c.managerID(), epoch, p.TodosTold)
	h.takeFleetSessionsFrom(m, p, raws)
	taken()
	return true
}
