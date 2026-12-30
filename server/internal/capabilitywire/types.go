// Package capabilitywire is the domain-neutral contract for capability ownership: one saved owner
// and a generation per capability (table capability_owners). The capability name is passed by the
// caller; this package knows no platform, connector or plugin id. User sync, the Lark bot and later
// capabilities share the same owner transaction.
//
//persona:layer contract
package capabilitywire

import (
	"context"
	"errors"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Owner is who writes a capability's state. A capability without a row belongs to the built-in.
type Owner string

const (
	OwnerBuiltin   Owner = "builtin"
	OwnerExtension Owner = "extension"
)

// SuccessorID is the public id of the extension that may take a capability over.
type SuccessorID string

// ContributionID is the reserved hub contribution (connector or channel) a successor may provide.
type ContributionID string

// Tenure is one owner's stretch of a capability. Generation grows by one at every change of owner,
// so work that began under an earlier generation is told apart even when the same owner returns.
type Tenure struct {
	Owner      Owner
	Generation int64
	// Extension is the public id of the extension owner, "" while the built-in owns it.
	Extension SuccessorID
}

// FirstTenure is the tenure of a capability that never changed hands.
func FirstTenure() Tenure { return Tenure{Owner: OwnerBuiltin, Generation: 1} }

// SuccessorDecl names the one verified extension that may take a capability over and the reserved
// hub contribution it may provide. The composition root supplies every id; core writes none.
type SuccessorDecl struct {
	Capability     string
	Point          string
	ExtensionID    SuccessorID
	ContributionID ContributionID
}

// ErrNotOwner refuses a write under a tenure that is over or no longer current.
var ErrNotOwner = errors.New("capability owner changed")

// Records is a successor extension's structured record storage as one run may use it. A commit is
// the whole batch, stored together or not at all; its guards and operations are held to the same
// rules as a commit of the extension's own.
type Records interface {
	StorageRequest(ctx context.Context) (wire.StorageRequestResult, error)
	RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error)
	RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error)
	RecordsCommit(ctx context.Context, p wire.RecordsCommitParams) (wire.RecordsCommitResult, error)
}

// TenureReader reads a capability's saved tenure from the host store. *db.DB implements it.
type TenureReader interface {
	CapabilityTenure(ctx context.Context, capability string) (Tenure, error)
}
