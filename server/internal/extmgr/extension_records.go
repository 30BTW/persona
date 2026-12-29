package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

// recordInitializationRefs returns manager-generated stable data pseudonyms. The storage key is deliberately not an
// installation timestamp: explicit restore rebinds the same stable space, so plugin business keys remain readable.
// These values are not the current installation generation (db.ExtensionInstallationScope / quickInstallation), the
// phone-visible deviceRelayInstallationID, or the process run checked by the RecordStore; each has its own lifetime.
func recordInitializationRefs(managerID, storageKey string) (ownerRef, installationRef string) {
	if managerID == "" {
		managerID = "local"
	}
	owner := sha256.Sum256([]byte("persona-records-owner/v1\x00" + managerID))
	ownerRef = hex.EncodeToString(owner[:])
	installation := sha256.Sum256([]byte("persona-records-installation/v1\x00" + ownerRef + "\x00" + storageKey))
	return ownerRef, hex.EncodeToString(installation[:])
}

type businessRecordStorage interface {
	ExtensionRecordsGet(context.Context, extension.StorageScope, extension.RecordGetQuery) (extension.RecordGetResult, error)
	ExtensionRecordsScan(context.Context, extension.StorageScope, extension.RecordScanQuery) (extension.RecordScanResult, error)
	ExtensionRecordsCommitPart(context.Context, extension.StorageScope, extension.RecordPartRequest) (extension.RecordCommitResult, error)
}

// recordsCall is the only public dispatch for structured records. The method,
// exact collection grants, installation epoch, grant digest and active run are
// checked before the database receives a typed command. Request bodies never
// choose a space, installation, SQL statement or partition.
func (ps *extensions) recordsCall(ctx context.Context, p *extension.Extension, method string, params json.RawMessage) (any, error) {
	if ps.h == nil {
		return nil, storeError(ctx, storage.ErrUnavailable)
	}
	backend, ok := ps.h.opts.Store.(businessRecordStorage)
	if !ok {
		return nil, storeError(ctx, storage.ErrUnavailable)
	}
	scope, err := ps.storageScope(p, host.InvocationRun(ctx))
	if err != nil || scope.Granted == nil {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	if err := wire.ValidateParams(method, params); err != nil {
		return nil, storeError(ctx, storage.ErrInvalid)
	}

	write := method == "storage.records.commit"
	if write && !ps.h.moduleCallAllowed(ctx, p, true) {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	release, err := ps.storageGate.Acquire(ctx, scope.Plugin, write)
	if err != nil {
		return nil, storeError(ctx, storage.MapRecordError(err))
	}
	defer release()
	timeout := 5 * time.Second
	if write {
		// The final part can publish thousands of rows in one transaction.
		timeout = 30 * time.Second
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var result any
	switch method {
	case "storage.records.get":
		var in wire.RecordsGetParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		if !scope.Granted.AllowsRecord(extension.RecordCollection(in.Collection)) {
			return nil, storeError(ctx, storage.ErrDenied)
		}
		query := extension.RecordGetQuery{Collection: extension.RecordCollection(in.Collection)}
		for _, key := range in.Keys {
			query.Keys = append(query.Keys, extension.RecordLogicalKey(key))
		}
		if err := storage.ValidateRecordGet(query); err != nil {
			return nil, storeError(ctx, err)
		}
		value, err := backend.ExtensionRecordsGet(call, scope, query)
		if err != nil {
			return nil, storeError(ctx, storage.MapRecordError(err))
		}
		result = storage.RecordGetWire(value)
	case "storage.records.scan":
		var in wire.RecordsScanParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		if !scope.Granted.AllowsRecord(extension.RecordCollection(in.Collection)) {
			return nil, storeError(ctx, storage.ErrDenied)
		}
		query, err := storage.RecordScanQuery(in)
		if err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		if err := storage.ValidateRecordScan(query); err != nil {
			return nil, storeError(ctx, err)
		}
		value, err := backend.ExtensionRecordsScan(call, scope, query)
		if err != nil {
			return nil, storeError(ctx, storage.MapRecordError(err))
		}
		result = storage.RecordScanWire(value)
	case "storage.records.commit":
		var in wire.RecordsCommitParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, storeError(ctx, storage.ErrInvalid)
		}
		req, err := storage.CommitRequest(in, scope.Granted)
		if err != nil {
			return nil, storeError(ctx, err)
		}
		if !storage.GuardsAllowed(scope.Granted, req.Guards) {
			return nil, storeError(ctx, storage.ErrDenied)
		}
		if err := storage.ValidateRecordRequest(in.RequestID, time.Now()); err != nil {
			return nil, storeError(ctx, err)
		}
		value, err := backend.ExtensionRecordsCommitPart(call, scope, req)
		if err != nil {
			return nil, storeError(ctx, storage.MapRecordError(err))
		}
		result = storage.RecordCommitWire(value)
	default:
		return nil, storeError(ctx, storage.ErrInvalid)
	}
	encoded, err := json.Marshal(result)
	if err != nil || wire.ValidateResult(method, encoded) != nil {
		return nil, storeError(ctx, storage.ErrCorrupt)
	}
	return result, nil
}
