package syncsucc

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

// Backend is the record and run engine the manager's database implements.
type Backend interface {
	ExtensionRecordsGet(ctx context.Context, scope extension.StorageScope, query extension.RecordGetQuery) (extension.RecordGetResult, error)
	ExtensionRecordsScan(ctx context.Context, scope extension.StorageScope, query extension.RecordScanQuery) (extension.RecordScanResult, error)
	ExtensionRecordsCommitPart(ctx context.Context, scope extension.StorageScope, req extension.RecordPartRequest) (extension.RecordCommitResult, error)
	ExtensionStorage(ctx context.Context, scope extension.StorageScope, initial json.RawMessage, update db.StorageUpdate) (any, error)
}

// Handle is one run's view of the successor extension's structured storage. It implements the same surface as the
// extension's syncstore.Records.
type Handle struct {
	backend Backend
	scope   extension.StorageScope
}

// Scope builds the storage scope for an installation and a run.
func Scope(rec extension.Record, run string) (extension.StorageScope, error) {
	if run == "" || rec.Granted.Storage == nil {
		return extension.StorageScope{}, storage.ErrDenied
	}
	return extension.StorageScope{
		Plugin: rec.StorageKey(), PublicID: rec.ID, InstalledAt: rec.InstalledAt, UpdatedAt: rec.UpdatedAt,
		Run: run, Granted: rec.Granted.Storage,
	}, nil
}

// Open returns a handle on the given run, which must be the process's active run or a host run bound with BindHostRun.
func Open(backend Backend, rec extension.Record, run string) (*Handle, error) {
	scope, err := Scope(rec, run)
	if err != nil {
		return nil, err
	}
	return &Handle{backend: backend, scope: scope}, nil
}

// BindHostRun replaces the space's active run with a fresh host run after the process stopped, fencing its leases.
func BindHostRun(ctx context.Context, backend Backend, rec extension.Record) (*Handle, error) {
	run, err := newRun()
	if err != nil {
		return nil, err
	}
	scope, err := Scope(rec, run)
	if err != nil {
		return nil, err
	}
	scope.Start = true
	initial, _ := json.Marshal(storage.NewState())
	if _, err := backend.ExtensionStorage(ctx, scope, initial, db.StorageUpdate(storage.BindRun(run))); err != nil {
		return nil, err
	}
	scope.Start = false
	return &Handle{backend: backend, scope: scope}, nil
}

func newRun() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "host-" + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func (h *Handle) StorageRequest(context.Context) (wire.StorageRequestResult, error) {
	return wire.StorageRequestResult{RequestID: storage.NewRequestID(time.Now())}, nil
}

func (h *Handle) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	query := extension.RecordGetQuery{Collection: extension.RecordCollection(p.Collection)}
	for _, key := range p.Keys {
		query.Keys = append(query.Keys, extension.RecordLogicalKey(key))
	}
	if err := storage.ValidateRecordGet(query); err != nil {
		return wire.RecordsGetResult{}, err
	}
	got, err := h.backend.ExtensionRecordsGet(ctx, h.scope, query)
	if err != nil {
		return wire.RecordsGetResult{}, err
	}
	return storage.RecordGetWire(got), nil
}

func (h *Handle) RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	query, err := storage.RecordScanQuery(p)
	if err != nil {
		return wire.RecordsScanResult{}, err
	}
	if err := storage.ValidateRecordScan(query); err != nil {
		return wire.RecordsScanResult{}, err
	}
	got, err := h.backend.ExtensionRecordsScan(ctx, h.scope, query)
	if err != nil {
		return wire.RecordsScanResult{}, err
	}
	return storage.RecordScanWire(got), nil
}

func (h *Handle) RecordsCommit(ctx context.Context, batch wire.RecordsCommitParams) (wire.RecordsCommitResult, error) {
	guards, err := storage.CommitGuards(batch.Guards)
	if err != nil {
		return wire.RecordsCommitResult{}, err
	}
	if !storage.GuardsAllowed(h.scope.Granted, guards) {
		return wire.RecordsCommitResult{}, storage.ErrDenied
	}
	ops, err := storage.CommitOperations(batch.Ops, h.scope.Granted)
	if err != nil {
		return wire.RecordsCommitResult{}, err
	}
	requestID := batch.RequestID
	if requestID == "" {
		requestID = storage.NewRequestID(time.Now())
	}
	plan, err := storage.PlanRecordBatch(requestID, guards, ops)
	if err != nil {
		return wire.RecordsCommitResult{}, err
	}
	var result extension.RecordCommitResult
	for i := 0; i < plan.PartCount; i++ {
		part, err := plan.Part(i)
		if err != nil {
			return wire.RecordsCommitResult{}, err
		}
		result, err = h.backend.ExtensionRecordsCommitPart(ctx, h.scope, part)
		if err != nil {
			return wire.RecordsCommitResult{}, err
		}
	}
	return storage.RecordCommitWire(result), nil
}
