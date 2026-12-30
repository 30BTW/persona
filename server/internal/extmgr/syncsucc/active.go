package syncsucc

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrNotOwner refuses a call to or from an extension that does not own the reserved channel. Nothing was sent.
var ErrNotOwner = &rpc.Error{Code: extension.CodePermissionDenied, Message: "the channel is not owned by this extension run"}

// RunOwner is the generation of the reserved channel's owner that an extension's program was started under. A program
// keeps the one it was started with: when the channel goes away and comes back, what the old program still says is told
// apart from what the new one says.
type RunOwner struct{ bound atomic.Pointer[boundRun] }

type boundRun struct {
	run        string
	generation int64
}

// Start says whether the program being initialized (ctx is its initialization's) serves channel id, and binds it to the
// owner it serves the reserved one as. An owner that cannot be read is an error: a program started without its channel
// would stay without it.
func (o *RunOwner) Start(ctx context.Context, store any, rule Rule, id, extID string, reg *extension.Registry) (bool, error) {
	if !rule.Matches("channel", id) {
		return true, nil
	}
	held, err := rule.Holder(ctx, store, "channel")
	if err != nil {
		return false, err
	}
	if !rule.MayRegister("channel", id, extID, held, reg) {
		o.bound.Store(nil)
		return false, nil
	}
	o.bound.Store(&boundRun{run: host.InvocationRun(ctx), generation: held.Generation})
	return true, nil
}

// Generation is the owner generation of the program a call came from, 0 when it serves the reserved channel as nobody.
func (o *RunOwner) Generation(ctx context.Context) int64 {
	if b := o.bound.Load(); b != nil && b.run != "" && b.run == host.InvocationRun(ctx) {
		return b.generation
	}
	return 0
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
