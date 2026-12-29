package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
)

// addOwnedLocalMachine adds a dedicated local machine: only ever owner's, never the carrier's (OwnerRequired). It is
// exposed only through the authenticated admin machine endpoint.
func (h *Hub) addOwnedLocalMachine(ctx context.Context, mc *MachineConfig, owner string) error {
	if mc.Kind != "local" || owner == "" || owner == h.devicesOwner() {
		return refuseAdd(http.StatusBadRequest, "invalid_manager", errors.New("a local machine requires an explicit non-carrier manager"))
	}
	return h.addMachineTo(ctx, mc, owner, "admin")
}

// addMachineTo adds mc as manager owner's (not the carrier) from the start: the owner is reserved durably before the
// entry can reach any manager. A crash between the writes leaves either an unused owner reservation or an entry with
// its owner already stored, never one the carrier ran first. A local machine is a dedicated one (OwnerRequired); any
// other is owner's as one moved to it is (moveMachine): owner offline, it waits in hub.json until owner connects. by
// is who added it, for the log.
func (h *Hub) addMachineTo(ctx context.Context, mc *MachineConfig, owner, by string) error {
	if owner == "" || owner == h.devicesOwner() {
		return refuseAdd(http.StatusBadRequest, "invalid_manager", errors.New("a machine added to a manager names one other than the carrier"))
	}
	if mc.Kind == "local" {
		mc.OwnerRequired = true
	}
	h.moving.managers.RLock()
	defer h.moving.managers.RUnlock()
	d := &h.devices
	d.moving.Lock()
	defer d.moving.Unlock()
	if !h.knownManager(ctx, owner) {
		return refuseAdd(http.StatusBadRequest, "no_manager", fmt.Errorf("%w: %q", errUnknownManager, owner))
	}
	store := h.managerStore()
	if store == nil {
		return refuseAdd(http.StatusServiceUnavailable, "ownership_unavailable", errOwnersUnknown)
	}
	if err := h.readOwnersMoving(ctx); err != nil {
		return err
	}
	if h.machineIDTaken(mc.ID) {
		return refuseAdd(http.StatusConflict, "exists", errors.New("machine already exists"))
	}
	if err := h.devices.owners.ReserveAndPublish(ctx, store, mc.ID, owner, func() error {
		return h.addMachineMoving(mc, by)
	}); err != nil {
		return err
	}
	return nil
}

// releaseDedicatedMachineMoving revokes a removed manager's ownership without
// handing its local process to the carrier. d.moving is held by releaseMachines.
func (h *Hub) releaseDedicatedMachineMoving(ctx context.Context, mid string) error {
	store := h.managerStore()
	if store == nil {
		return errOwnersUnknown
	}
	if err := h.devices.owners.ReleaseDedicated(ctx, store, mid); err != nil {
		return err
	}
	h.machineHandedOver(mid, assignment.Unavailable)
	return nil
}

// releaseManagerDedicatedMachines runs before identity revocation while the
// manager-removal lock is held. A failed owner write must leave the identity in
// place, rather than report a completed removal with a reusable stale assignment.
func (h *Hub) releaseManagerDedicatedMachines(ctx context.Context, owner string) error {
	d := &h.devices
	d.moving.Lock()
	defer d.moving.Unlock()
	relevant := false
	for _, mc := range h.cfgEntries() {
		if mc.OwnerRequired && (h.entryOwner(mc.ID) == owner || h.entryOwner(mc.ID) == assignment.Unavailable) {
			relevant = true
			break
		}
	}
	if !relevant {
		return nil
	}
	if err := h.readOwnersMoving(ctx); err != nil {
		return err
	}
	for _, mc := range h.cfgEntries() {
		if mc.OwnerRequired && h.entryOwner(mc.ID) == owner {
			if err := h.releaseDedicatedMachineMoving(ctx, mc.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
