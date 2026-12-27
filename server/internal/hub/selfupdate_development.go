package hub

import (
	"context"
	"maps"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

// developmentView is an alias of the updateprogram wire shape (same JSON tags/contract).
type developmentView = updateprogram.DevelopmentView

func (h *Hub) developmentManagerPlatforms(ctx context.Context) ([]string, error) {
	byManager := make(map[string]string)
	record := func(id, role, goos, arch string) {
		if role == bus.RoleManager && !h.builtinManager(id) && goos != "" && arch != "" {
			byManager[id] = goos + "-" + arch
		}
	}
	if store := h.busStore(); store != nil {
		identities, err := h.busIdentities(ctx, store)
		if err != nil {
			return nil, err
		}
		for _, identity := range identities {
			record(identity.ID, identity.Role, identity.OS, identity.Arch)
		}
	}
	for _, peer := range h.busRoster() {
		record(peer.ID, peer.Role, peer.OS, peer.Arch)
	}
	platforms := slices.AppendSeq([]string{}, maps.Values(byManager))
	slices.Sort(platforms)
	return slices.Compact(platforms), nil
}

// Build only this Hub and the platforms its registered computers last reported.
// Offline computers keep their platform; never-seen computers supply none yet.
func (h *Hub) developmentComputerPlatforms(allOwners bool) []string {
	platforms := []string{runtime.GOOS + "-" + runtime.GOARCH}
	for _, mc := range h.knownEntries() {
		if !allOwners && h.entryOwner(mc.ID) != h.devicesOwner() {
			continue
		}
		if m := h.machineByID(mc.ID); m != nil {
			s := m.snapshot()
			if s.OS != "" && s.Arch != "" {
				platforms = append(platforms, s.OS+"-"+s.Arch)
			}
		}
	}
	slices.Sort(platforms)
	return slices.Compact(platforms)
}
