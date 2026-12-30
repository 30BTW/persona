package syncsucc

import (
	"context"

	"github.com/nwverse/persona/server/internal/capabilitywire"
)

// OwnerReader reads one capability's saved tenure. *db.DB implements it; a store without it has
// no capability rows and every capability belongs to the built-in.
type OwnerReader interface {
	CapabilityTenure(ctx context.Context, capability string) (capabilitywire.Tenure, error)
}

// SavedOwner reads the saved tenure of one capability for a registration or call gate. Without a
// reader the built-in first tenure is reported, as when the hub store has no capability table.
// The extension id travels with the owner so a gate can require the exact saved plugin.
func SavedOwner(ctx context.Context, store any, capability string) (capabilitywire.Tenure, error) {
	reader, ok := store.(OwnerReader)
	if !ok {
		return capabilitywire.FirstTenure(), nil
	}
	return reader.CapabilityTenure(ctx, capability)
}
