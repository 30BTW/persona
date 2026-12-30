package syncsucc

import (
	"context"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrNotOwner refuses a call to or from an extension that does not own the reserved channel. Nothing was sent.
var ErrNotOwner = &rpc.Error{Code: extension.CodePermissionDenied, Message: "the channel is not owned by this extension run"}

// CheckChannelCall is the entry gate for a plugin's channel call: a reserved channel is served
// only by the verified extension that currently owns it. Ordinary channels pass.
func CheckChannelCall(ctx context.Context, store any, rule Rule, id, extID string, reg *extension.Registry) error {
	if Owns(ctx, store, rule, "channel", id, extID, reg) {
		return nil
	}
	return ErrNotOwner
}

// ExtensionOwnerReader lists every capability row owned by an extension. *db.DB implements it.
type ExtensionOwnerReader interface {
	ExtensionCapabilityOwners(ctx context.Context) ([]capabilitywire.Tenure, error)
}

// RemovalGate builds the registry removal callback. It reads all extension-owned rows directly,
// without build-time successor declarations, so a trimmed build still protects an extension that
// owns data.
func RemovalGate(store any) func(context.Context, extension.Record) error {
	reader, ok := store.(ExtensionOwnerReader)
	if !ok {
		return MayRemove(func(context.Context) ([]capabilitywire.Tenure, error) { return nil, nil })
	}
	return MayRemove(reader.ExtensionCapabilityOwners)
}
