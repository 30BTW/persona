package hub

import (
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/updatelayers"
)

// layerInputs gathers what the status layers merge: the online managers' switch objects and the computers' deploy
// states. It takes the roster's and the machine list's own locks, so no update lock may be held when it is called.
func (h *Hub) layerInputs() ([]updatelayers.ManagerInput, []updatelayers.NodeInput) {
	var managers []updatelayers.ManagerInput
	for _, p := range h.busRoster() {
		if p.Role != bus.RoleManager {
			continue
		}
		managers = append(managers, updatelayers.ManagerInput{ID: p.ID, Name: p.Name, Online: true, Switch: p.Switch})
	}
	var nodes []updatelayers.NodeInput
	for _, m := range h.machineList() {
		nodes = append(nodes, updatelayers.NodeInput{ID: m.ID, Name: m.Name, DeployPhase: m.DeployPhase,
			LegacyRunners: m.LegacyRunners})
	}
	return managers, nodes
}

// layersLocked merges the layers now and keeps the hub's epoch and revision: the revision moves only when the status
// changes. u.mu is held; managers and nodes are what layerInputs gathered before the lock was taken.
func (u *updater) layersLocked(now time.Time, managers []updatelayers.ManagerInput, nodes []updatelayers.NodeInput) updatelayers.Layers {
	var to updatelayers.Version
	if r := u.release; r != nil && r.Manifest != nil {
		to = updatelayers.Version{Version: r.Manifest.Version, Build: r.Manifest.Build}
	}
	hub := updatelayers.HubInput{State: u.state, From: updatelayers.Version{Version: u.h.version, Build: u.h.build.Number}, To: to}
	for _, b := range u.busy {
		hub.Busy = append(hub.Busy, updatelayers.Ref{Kind: "conversation", ID: b.SessionID, Title: b.Title})
	}
	l := updatelayers.Build(now, "", 0, to, hub, managers, nodes)
	u.layerSince.Stamp(l.Items, now)
	first := u.layerEpoch == ""
	if first {
		u.layerEpoch, u.layerRev = randomHex(16), 1
	}
	l.Epoch = u.layerEpoch
	if !first && !l.Equal(u.lastLayers) {
		u.layerRev++
	}
	l.Revision = u.layerRev
	u.lastLayers = l
	return l
}

// layerSummary is the layers' result at this moment, kept with a history record. It takes the update lock itself.
func (u *updater) layerSummary(now time.Time) []updatelayers.Summary {
	managers, nodes := u.h.layerInputs()
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.layersLocked(now, managers, nodes).Summary()
}

// layerDetail is one item of the layers with its titles and refs: the authorized detail. It takes the update lock itself.
func (u *updater) layerDetail(id string) (updatelayers.Item, bool) {
	managers, nodes := u.h.layerInputs()
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.layersLocked(time.Now(), managers, nodes).Find(id)
}
