package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type businessStorage interface {
	ExtensionStorage(context.Context, extension.StorageScope, json.RawMessage, db.StorageUpdate) (any, error)
	RetainedExtensionStorage(context.Context, extension.StorageScope) ([]db.ExtensionStorageRetained, error)
	RestoreExtensionStorage(context.Context, extension.StorageScope, string, string, string, json.RawMessage, db.StorageUpdate) error
}

type businessStorageReader interface {
	ExtensionStorageRead(context.Context, extension.StorageScope, db.StorageUpdate) (any, error)
}

type businessStorageScopeChecker interface {
	ExtensionStorageCheckScope(context.Context, extension.StorageScope) error
}

func (ps *extensions) storageScope(p *extension.Extension, run string) (storage.Scope, error) {
	if p == nil || !p.Record.UsesPublicRuntime() || p.Record.Granted.Storage == nil && p.Record.Granted.Secrets == nil || run == "" {
		return storage.Scope{}, storage.ErrDenied
	}
	return storage.Scope{Plugin: p.Record.StorageKey(), PublicID: p.Record.ID, InstalledAt: p.Record.InstalledAt, UpdatedAt: p.Record.UpdatedAt, Run: run, Granted: p.Record.Granted.Storage, Secrets: p.Record.Granted.Secrets}, nil
}

func storeError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	code, key, _ := storage.Classify(err)
	return &rpc.Error{Code: code, Message: i18n.T(i18n.From(ctx), "extension-storage."+key)}
}

func (ps *extensions) storageBackend() (businessStorage, error) {
	if ps.h == nil {
		return nil, storage.ErrUnavailable
	}
	backend, ok := ps.h.opts.Store.(businessStorage)
	if !ok {
		return nil, storage.ErrUnavailable
	}
	return backend, nil
}

// storageCall runs only on the authenticated stdio callback of this exact
// installation/run. A hub HTTP scope and public extension ID cannot call it.
func (ps *extensions) storageCall(ctx context.Context, p *extension.Extension, method string, params json.RawMessage) (any, error) {
	return ps.execStorageCall(ctx, p, host.InvocationRun(ctx), method, params)
}

func (ps *extensions) execStorageCall(ctx context.Context, p *extension.Extension, run, method string, params json.RawMessage) (any, error) {
	backend, err := ps.storageBackend()
	if err != nil {
		return nil, storeError(ctx, err)
	}
	scope, err := ps.storageScope(p, run)
	if err != nil || scope.Granted == nil {
		return nil, storeError(ctx, storage.ErrDenied)
	}
	var checkScope func(context.Context, storage.Scope) error
	if checker, ok := backend.(businessStorageScopeChecker); ok {
		checkScope = checker.ExtensionStorageCheckScope
	}
	var runRead func(context.Context, storage.Scope, func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error)
	if reader, ok := backend.(businessStorageReader); ok {
		runRead = func(c context.Context, s storage.Scope, u func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
			return reader.ExtensionStorageRead(c, s, u)
		}
	}
	runWrite := func(c context.Context, s storage.Scope, init json.RawMessage, u func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error) {
		return backend.ExtensionStorage(c, s, init, u)
	}
	value, err := storage.RunCall(ctx, &ps.storageGate, scope, method, params, checkScope, runRead, runWrite)
	return value, storeError(ctx, err)
}

// storageStart binds the run in the same initialize attempt before any guest
// storage access. Replacing a run fences previous queue leases as unknown.
func (ps *extensions) storageStart(ctx context.Context, p *extension.Extension) error {
	if p.Record.Granted.Storage == nil && p.Record.Granted.Secrets == nil {
		return nil
	}
	backend, err := ps.storageBackend()
	if err != nil {
		return err
	}
	scope, err := ps.storageScope(p, host.InvocationRun(ctx))
	if err != nil {
		return err
	}
	scope.Start = true
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	initial, _ := json.Marshal(storage.NewState())
	_, err = backend.ExtensionStorage(call, scope, initial, storage.BindRun(scope.Run))
	return err
}

// storageRuntimeContext keeps a restored process alive until the manager stops,
// not merely until the authenticated restore HTTP request has returned.
func (ps *extensions) storageRuntimeContext() context.Context {
	return ps.runtimeContext(nil)
}

type storageRestoreRequest struct {
	Source    string `json:"source"`
	RequestID string `json:"request_id"`
}

func storageOwnerAllowed(ctx context.Context) bool {
	p := principalOf(ctx)
	return p.Owner && p.Extension == "" && !p.Paired && p.Role != roleAnswer
}

func (h *Manager) storageRoutes(api *http.ServeMux) {
	owner := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !storageOwnerAllowed(r.Context()) || h.extensions == nil {
				writeExtensionResponseError(w, r, http.StatusForbidden, "permission_denied", i18n.Err("extension-storage.denied"))
				return
			}
			next(w, r)
		}
	}
	h.ownerRecordRoutes(api, owner)
	api.HandleFunc("GET /api/v1/extensions/{id}/-/storage/retained", owner(func(w http.ResponseWriter, r *http.Request) {
		scope := storage.Scope{PublicID: r.PathValue("id"), Owner: true}
		backend, err := h.extensions.storageBackend()
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		rows, err := backend.RetainedExtensionStorage(ctx, scope)
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		writeExtensionJSON(w, r, map[string]any{"items": rows})
	}))
	api.HandleFunc("POST /api/v1/extensions/{id}/-/storage/purge", owner(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Source     string    `json:"source"`
			Generation time.Time `json:"generation"`
		}
		if !readStorageRequest(w, r, &in) || in.Source == "" || len(in.Source) > 80 || in.Generation.IsZero() {
			writeStorageHTTPError(w, r, storage.ErrInvalid)
			return
		}
		scope := storage.Scope{PublicID: r.PathValue("id"), InstalledAt: in.Generation, Owner: true}
		ps := h.extensions
		ps.packageMu.Lock()
		defer ps.packageMu.Unlock()
		purged, err := ps.reg.PurgeRetainedSpace(r.Context(), scope, in.Source, actorOr(r, "owner"))
		var left *extension.LeftoverError
		if err == nil || errors.As(err, &left) {
			h.syncExtensionNodesEverywhere(ps.runtimeContext(r.Context())) // its files on the computers go too
		}
		if left != nil {
			h.logf("extensions: removing retained files in %s: %v", left.Path, left.Err)
			writeExtensionResponseError(w, r, http.StatusInternalServerError, "cleanup_failed",
				i18n.Err("extension-storage.cleanup_failed", i18n.Args{"path": left.Path}))
			return
		}
		if err != nil {
			h.logf("extensions: purging retained data for %s: %v", scope.PublicID, err)
			writeStorageHTTPError(w, r, err)
			return
		}
		writeExtensionJSON(w, r, map[string]bool{"purged": purged})
	}))
	api.HandleFunc("POST /api/v1/extensions/{id}/-/storage/restore", owner(func(w http.ResponseWriter, r *http.Request) {
		h.restoreStorage(w, r, false)
	}))
}

func (h *Manager) restoreStorage(w http.ResponseWriter, r *http.Request, requireClaim bool) {
	var in storageRestoreRequest
	if !readStorageRequest(w, r, &in) || in.Source == "" || len(in.Source) > 80 || len(in.RequestID) > 80 || in.RequestID == "" {
		writeStorageHTTPError(w, r, storage.ErrInvalid)
		return
	}
	h.extensions.packageMu.Lock()
	defer h.extensions.packageMu.Unlock()
	p := h.extensions.reg.SnapshotExact(r.PathValue("id"))
	scope, err := h.extensions.storageScope(p, "owner-restore")
	if err != nil {
		writeStorageHTTPError(w, r, err)
		return
	}
	scope.Owner = true
	err = h.authorizeRestore(r.Context(), p, &scope, in, actorOr(r, "owner"))
	// A full device can reconnect a claim, but cannot restore arbitrary storage.
	if err == nil && requireClaim && scope.RestoreClaim == nil {
		err = i18n.Err("extension-storage.restore_changed")
	}
	if err != nil {
		writeExtensionResponseError(w, r, http.StatusConflict, "restore_unverified", err)
		return
	}
	backend, err := h.extensions.storageBackend()
	if err != nil {
		writeStorageHTTPError(w, r, err)
		return
	}
	canonical, _ := json.Marshal(in)
	sum := sha256.Sum256(canonical)
	fingerprint := hex.EncodeToString(sum[:])
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	initial, _ := json.Marshal(storage.NewState())
	err = backend.RestoreExtensionStorage(ctx, scope, in.Source, in.RequestID, fingerprint, initial, func(raw json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
		return storage.RestoreState(raw)
	})
	if err != nil {
		if scope.RestoreClaim != nil && (errors.Is(err, extension.ErrStorageScope) || errors.Is(err, db.ErrHealthAuthorityConflict)) {
			writeExtensionResponseError(w, r, http.StatusConflict, "restore_changed", i18n.Err("extension-storage.restore_changed"))
			return
		}
		writeStorageHTTPError(w, r, err)
		return
	}
	// An earlier restore may already have attached the space while the
	// running program exhausted its admission checks. Start it again after commit.
	h.extensions.apply(h.extensions.storageRuntimeContext(), scope.PublicID)
	writeExtensionJSON(w, r, map[string]bool{"restored": true})
}

func readStorageRequest(w http.ResponseWriter, r *http.Request, in any) bool {
	reader := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	reader.DisallowUnknownFields()
	return reader.Decode(in) == nil && reader.Decode(new(any)) == io.EOF
}

func writeStorageHTTPError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, extension.ErrClaimedStorage):
		writeExtensionResponseError(w, r, http.StatusConflict, "storage_claimed", i18n.Err("extension-storage.claimed"))
	case errors.Is(err, extension.ErrStorageOccupied):
		writeExtensionResponseError(w, r, http.StatusConflict, "restore_occupied", i18n.Err("extension-storage.restore_occupied"))
	default:
		code, key, status := storage.Classify(err)
		writeExtensionResponseError(w, r, status, code, errors.New(i18n.T(i18n.From(r.Context()), "extension-storage."+key)))
	}
}
