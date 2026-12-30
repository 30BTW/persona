package extension

import (
	"context"
	"errors"
	"slices"
	"time"
)

// StorageScope is trusted manager metadata, never source-supplied request params.
// Data identity is the persisted installation epoch, not the public name alone.
type StorageScope struct {
	Plugin      string
	PublicID    string
	InstalledAt time.Time
	UpdatedAt   time.Time
	Run         string
	Granted     *StoragePermission
	Secrets     *SecretsPermission
	// Owner is set only from authenticated manager caller metadata for explicit
	// retention actions, never from a source operation or HTTP request body.
	Owner bool
	// Review pins the installed package for a scoped admin reconnect.
	Review *Record
	// RestoreClaim is supplied only by the owner restore handler, after it verifies
	// the local installation against the claimed module contract.
	RestoreClaim *storageClaim
	// Start is set only by the exact host initialization attempt to bind a new
	// runtime. Ordinary calls cannot replace the active run with a stale one.
	Start bool
	// ModuleID identifies a built-in record source. ManagerID also scopes admin reconnect confirmations.
	// They are never populated from extension input or an HTTP body. Module spaces have no plugin installation
	// row or runtime attempt; the database derives their stable space from both identities.
	ModuleID  string
	ManagerID string
}

// storageClaim binds a verified package to the ownership revision reviewed for restore.
// The storage key, space and new installation come from the ordinary restore scope.
type storageClaim struct {
	Epoch              int64
	PreviousGeneration int64
	Package            Record
	Actor              string
}

// AuthorizeRestore binds the verified package to this owner's storage scope.
// The database compares it to the locked installation before changing ownership.
func (s *StorageScope) AuthorizeRestore(epoch, previousGeneration int64, p Record, actor string) {
	s.RestoreClaim = &storageClaim{Epoch: epoch, PreviousGeneration: previousGeneration, Package: p, Actor: actor}
}

// ModuleRecordScope is the trusted scope of one built-in module's declared record collections. The module id
// becomes a "module:" storage key, which no extension id can use, and the manager id separates managers that
// share a database. Module spaces use a fixed epoch and run because a compiled-in module has neither an
// installation generation nor a guest process attempt.
func ModuleRecordScope(managerID, moduleID string, collections []string) StorageScope {
	if managerID == "" {
		managerID = "local"
	}
	records := slices.Clone(collections)
	slices.Sort(records)
	return StorageScope{
		Plugin:      "module:" + moduleID,
		PublicID:    moduleID,
		InstalledAt: time.Unix(0, 0).UTC(),
		UpdatedAt:   time.Unix(0, 0).UTC(),
		Run:         "builtin-module",
		Granted:     &StoragePermission{Records: records},
		ModuleID:    moduleID,
		ManagerID:   managerID,
	}
}

// StorageRetentionStore detaches business state and deletes installation secrets
// atomically on uninstall; legacy Stores keep their existing contract.
type StorageRetentionStore interface {
	DeleteExtensionRecordRetainingData(context.Context, Record, bool) error
	PrepareExtensionReinstall(context.Context, *Record) error
}

// RetainedSlotInspector reports whether an uninstalled generation's retained
// settings occupy id's storage slot. The unattended built-in handoff uses it to
// fail closed on a collision instead of adopting the retained configuration.
type RetainedSlotInspector interface {
	RetainedSlotExists(context.Context, string) (bool, error)
}

// ErrClaimedStorage protects the only authoritative copy, including while detached.
var ErrClaimedStorage = errors.New("claimed records must be kept")

// ErrStorageOccupied prevents replacing data created since reinstallation.
var ErrStorageOccupied = errors.New("new installation already has data")

// Storage scope errors carry categories only, never data, logical key content,
// SQL details, account credentials or a host-generated opaque handle.
var (
	ErrStorageScope  = errors.New("storage installation or runtime retired")
	ErrStorageQuota  = errors.New("storage quota exceeded")
	ErrStorageDenied = errors.New("storage permission denied")
)
