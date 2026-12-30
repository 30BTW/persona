package extmgr

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/healthclaim"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// ClaimMigrationService is the domain-neutral M4 orchestration seam. The composition root supplies the Health host
// adapter; the extension manager never imports the Health implementation.
type ClaimMigrationService interface {
	Preflight(context.Context, db.HealthMigrationPreflightInput) (db.HealthMigrationPreflightReport, error)
	FreezeAndBegin(context.Context, db.HealthMigrationPreflightReport, db.HealthMigrationConfirmation, string) (*db.HealthMigrationRun, error)
	Import(context.Context, string) error
	Verify(context.Context, string) (*db.HealthMigrationVerificationReadback, error)
	Claim(context.Context, string, [32]byte) (db.HealthAuthority, error)
	Resume(context.Context, string) (*db.HealthMigrationRun, error)
	Recovery(context.Context, string) (db.HealthMigrationRecoveryManifest, error)
	Abort(context.Context, string) (db.HealthMigrationRecoveryManifest, error)
	CurrentRun(context.Context) (*db.HealthMigrationRun, error)
}

type healthClaimView struct {
	ExtensionID string `json:"extension_id"`
	State       string `json:"state"`
	Epoch       int64  `json:"epoch"`
	ManagerID   string `json:"manager_id"`

	Target   *healthClaimTargetView   `json:"target,omitempty"`
	Evidence *healthClaimEvidenceView `json:"claim_evidence,omitempty"`

	// Installation is the verified current package/space inventory. It is diagnostic only; claim admission still
	// requires the durable authority and a fresh digest-bound preflight.
	Installation     *db.HealthMigrationInstallation `json:"installation,omitempty"`
	Available        bool                            `json:"claim_available"`
	Blockers         []string                        `json:"blockers,omitempty"`
	Reconnect        *storageRestoreRequest          `json:"reconnect,omitempty"`
	ReconnectBlocker string                          `json:"reconnect_blocker,omitempty"`

	// MigrationTables are the contract-approved RecordStore collections in the cutover summary.
	MigrationTables []string                            `json:"migration_tables,omitempty"`
	Preflight       *db.HealthMigrationPreflightReport  `json:"preflight,omitempty"`
	Run             *healthClaimRunView                 `json:"run,omitempty"`
	Recovery        *db.HealthMigrationRecoveryManifest `json:"recovery,omitempty"`
	Guidance        []string                            `json:"recovery_guidance,omitempty"`
}

type healthClaimTargetView struct {
	Extension              string `json:"extension"`
	StorageKey             string `json:"storage_key"`
	SpaceID                string `json:"space_id"`
	InstallationGeneration int64  `json:"installation_generation"`
}

type healthClaimEvidenceView struct {
	PackageVersion string `json:"package_version"`
	PackageDigest  string `json:"package_digest"`
}

type healthClaimRunView struct {
	MigrationID        string   `json:"migration_id"`
	Phase              string   `json:"phase"`
	Epoch              int64    `json:"epoch"`
	LastBatchIndex     int      `json:"last_batch_index"`
	RecordCount        int64    `json:"record_count"`
	Collections        []string `json:"tables,omitempty"`
	FailureStage       string   `json:"failure_stage,omitempty"`
	ErrorClass         string   `json:"error_class,omitempty"`
	SourceDigest       string   `json:"source_digest,omitempty"`
	ConversionDigest   string   `json:"conversion_digest,omitempty"`
	VerificationDigest string   `json:"verification_digest,omitempty"`
	TargetDigest       string   `json:"target_digest,omitempty"`
}

type healthClaimRequest struct {
	PreflightDigest string                            `json:"preflight_digest"`
	Token           string                            `json:"confirmation_token"`
	OwnerAssurance  string                            `json:"owner_assurance"`
	MigrationID     string                            `json:"migration_id,omitempty"`
	AvailableBytes  int64                             `json:"available_bytes"`
	Backup          *db.HealthMigrationBackupEvidence `json:"backup,omitempty"`
}

func (h *Manager) healthClaimRoutes(api *http.ServeMux,
	full func(func(http.ResponseWriter, *http.Request, *extension.Extension)) http.HandlerFunc) {
	const base = "/api/v1/extensions/{id}/-/health-claim"
	owner := func(f func(http.ResponseWriter, *http.Request, *extension.Extension)) http.HandlerFunc {
		return full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
			// The generic full boundary admits owner devices. Extension tokens are a different credential
			// family even if a trusted relay ever labels one as full; takeover must never be invoked by the
			// package being taken over.
			if principalOf(r.Context()).Extension != "" {
				writeExtensionResponseError(w, r, http.StatusForbidden, "owner_credential_required",
					errors.New("extension credentials cannot claim module ownership"))
				return
			}
			f(w, r, p)
		})
	}
	api.HandleFunc("GET "+base, owner(h.healthClaimStatus))
	api.HandleFunc("GET "+base+"/preflight", owner(h.healthClaimPreflight))
	api.HandleFunc("GET "+base+"/recovery", owner(h.healthClaimRecovery))
	api.HandleFunc("POST "+base, owner(h.healthClaimExecute))
	api.HandleFunc("POST "+base+"/reconnect", owner(func(w http.ResponseWriter, r *http.Request, _ *extension.Extension) {
		h.restoreStorage(w, r, true)
	}))
	api.HandleFunc("POST "+base+"/resume", owner(h.healthClaimResume))
	api.HandleFunc("POST "+base+"/abort", owner(h.healthClaimAbort))
}

func (h *Manager) healthClaimPolicy(id string) (modapi.ClaimedModulePolicy, bool) {
	policy := h.claimedModuleFor(id)
	if policy == nil {
		return nil, false
	}
	return policy, true
}

func (h *Manager) buildHealthClaimView(ctx context.Context, id string, includePreflight bool,
	input db.HealthMigrationPreflightInput) (healthClaimView, error) {
	policy, ok := h.healthClaimPolicy(id)
	if !ok {
		return healthClaimView{}, errHealthClaimNotModule
	}
	contract := policy.Contract()
	view := healthClaimView{
		ExtensionID:     string(contract.ID),
		ManagerID:       h.opts.ManagerID,
		MigrationTables: append([]string(nil), contract.RequiredRecords...),
	}

	ownership, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return view, err
	}
	view.State, view.Epoch = ownership.State, ownership.Epoch
	if ownership.Target.Extension != "" {
		view.Target = &healthClaimTargetView{
			Extension: string(ownership.Target.Extension), StorageKey: ownership.Target.StorageKey,
			SpaceID:                string(ownership.Target.SpaceID),
			InstallationGeneration: ownership.Target.InstallationGeneration,
		}
	}
	if ownership.Evidence.PackageVersion != "" || ownership.Evidence.PackageDigest != "" {
		view.Evidence = &healthClaimEvidenceView{
			PackageVersion: ownership.Evidence.PackageVersion, PackageDigest: ownership.Evidence.PackageDigest,
		}
	}

	if h.extensions != nil && h.extensions.reg != nil {
		current := h.extensions.reg.SnapshotExact(id)
		installation, inspectErr := h.InspectClaimedMigrationTarget(ctx, contract)
		if inspectErr == nil {
			view.Installation = &installation
		} else {
			view.Blockers = append(view.Blockers, "installation_unavailable")
		}
		if ownership.State == modapi.ModuleOwnershipClaimed && current != nil && current.Record.InstalledAt.UnixMicro() != ownership.Target.InstallationGeneration {
			offer, err := h.claimRestoreStatus(ctx, current, ownership)
			if err != nil {
				view.ReconnectBlocker = i18n.Localize(err, h.contextLang(ctx))
			} else {
				view.Reconnect = &offer
			}
		}
	}

	// Availability is recomputed from the current authority, installation and preflight report. A stale true value
	// from an earlier successful read must never survive a failed preflight or a terminal authority transition.
	view.Available = false
	if h.opts.ClaimMigration != nil {
		if run, runErr := h.opts.ClaimMigration.CurrentRun(ctx); runErr == nil && run != nil {
			view.Run = healthClaimRunFromDB(run)
			if view.State == modapi.ModuleOwnershipFrozen || view.Run.Phase != "" {
				if recovery, recErr := h.recoveryForRun(ctx, run.MigrationID); recErr == nil {
					view.Recovery = &recovery
					view.Guidance = healthclaim.RecoveryGuidance(recovery)
				}
			}
		}
	}
	if view.Installation != nil && !healthclaim.InstallationReady(view.Installation) {
		view.Blockers = append(view.Blockers, healthclaim.InstallationBlockers(view.Installation)...)
	}
	if h.opts.ClaimMigration == nil {
		view.Blockers = append(view.Blockers, "migration_service_unavailable")
	}
	if h.opts.ClaimMigration != nil && ownership.State == modapi.ModuleOwnershipLegacy && ownership.Epoch > 0 &&
		healthclaim.InstallationReady(view.Installation) {
		view.Available = true
	}

	if includePreflight {
		if ownership.State != modapi.ModuleOwnershipLegacy {
			return view, errHealthClaimAuthorityChanged
		}
		if h.opts.ClaimMigration == nil {
			return view, errHealthClaimMigrationUnavailable
		}
		input.Epoch = ownership.Epoch
		view.Available = false
		report, preflightErr := h.opts.ClaimMigration.Preflight(ctx, input)
		if preflightErr != nil {
			view.Available = false
			view.Blockers = append(view.Blockers, report.FailedChecks...)
			if report.Digest != "" {
				view.Preflight = &report
			}
			return view, preflightErr
		}
		view.Preflight = &report
		view.Available = report.OK && healthclaim.InstallationReady(view.Installation)
		if !report.OK {
			view.Blockers = append(view.Blockers, report.FailedChecks...)
		}
	}
	return view, nil
}

func healthClaimRunFromDB(run *db.HealthMigrationRun) *healthClaimRunView {
	if run == nil {
		return nil
	}
	out := &healthClaimRunView{
		MigrationID: run.MigrationID, Phase: run.Phase, Epoch: run.Epoch,
		LastBatchIndex: run.LastBatchIndex, RecordCount: run.RecordCount,
		Collections:  append([]string(nil), run.ApprovedCollections...),
		FailureStage: run.FailureStage, ErrorClass: run.ErrorClass,
	}
	if run.HasSnapshot() {
		out.SourceDigest = hex.EncodeToString(run.SnapshotDigest[:])
	}
	if run.HasConversion() {
		out.ConversionDigest = hex.EncodeToString(run.ConversionDigest[:])
	}
	if run.HasVerification() {
		out.VerificationDigest = hex.EncodeToString(run.VerificationDigest[:])
	}
	if run.HasTargetDigest() {
		out.TargetDigest = hex.EncodeToString(run.TargetDigest[:])
	}
	return out
}

func (h *Manager) recoveryForRun(ctx context.Context, migrationID string) (db.HealthMigrationRecoveryManifest, error) {
	if h.opts.ClaimMigration == nil || migrationID == "" {
		return db.HealthMigrationRecoveryManifest{}, errors.New("migration run is unavailable")
	}
	return h.opts.ClaimMigration.Recovery(ctx, migrationID)
}

func (h *Manager) healthClaimStatus(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
	id := r.PathValue("id")
	view, err := h.buildHealthClaimView(r.Context(), id, false, db.HealthMigrationPreflightInput{})
	if err != nil {
		h.writeHealthClaimError(w, r, err)
		return
	}
	writeExtensionJSON(w, r, view)
}

func (h *Manager) healthClaimPreflight(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
	input, err := h.healthClaimPreflightInput(r)
	if err != nil {
		writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "capacity_unavailable", err)
		return
	}
	id := r.PathValue("id")
	view, err := h.buildHealthClaimView(r.Context(), id, true, input)
	if err != nil && view.Preflight == nil {
		h.writeHealthClaimError(w, r, err)
		return
	}
	if err != nil {
		// The report is a failed preflight result, not a transport failure.
		writeExtensionJSON(w, r, view)
		return
	}
	writeExtensionJSON(w, r, view)
}

func (h *Manager) healthClaimPreflightInput(r *http.Request) (db.HealthMigrationPreflightInput, error) {
	q := r.URL.Query()
	in := db.HealthMigrationPreflightInput{}
	available, err := h.healthClaimAvailableBytes()
	if err != nil {
		return in, err
	}
	in.AvailableBytes = available
	if q.Get("backup_id") != "" || q.Get("backup_digest") != "" {
		in.Backup = db.HealthMigrationBackupEvidence{
			ID: q.Get("backup_id"), Digest: q.Get("backup_digest"),
			Verified:  q.Get("backup_verified") == "1" || q.Get("backup_verified") == "true",
			Protected: q.Get("backup_protected") == "1" || q.Get("backup_protected") == "true",
		}
	}
	return in, nil
}

func (h *Manager) healthClaimAvailableBytes() (int64, error) {
	if h.healthClaimFreeBytes != nil {
		return h.healthClaimFreeBytes()
	}
	return healthClaimDiskFreeBytes(h.dataDirOrTemp())
}

func (h *Manager) healthClaimRecovery(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
	id := r.PathValue("id")
	if _, ok := h.healthClaimPolicy(id); !ok {
		writeExtensionResponseError(w, r, http.StatusConflict, "not_claimed_module", errHealthClaimNotModule)
		return
	}
	migrationID := r.URL.Query().Get("migration_id")
	if migrationID == "" && h.opts.ClaimMigration != nil {
		if run, err := h.opts.ClaimMigration.CurrentRun(r.Context()); err == nil && run != nil {
			migrationID = run.MigrationID
		}
	}
	if migrationID == "" {
		writeExtensionResponseError(w, r, http.StatusNotFound, "recovery_not_found", errors.New("no migration run exists"))
		return
	}
	manifest, err := h.recoveryForRun(r.Context(), migrationID)
	if err != nil {
		h.writeHealthClaimError(w, r, err)
		return
	}
	writeExtensionJSON(w, r, map[string]any{
		"migration_id": migrationID,
		"recovery":     manifest,
		"guidance":     healthclaim.RecoveryGuidance(manifest),
	})
}

func (h *Manager) healthClaimExecute(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
	id := r.PathValue("id")
	if _, ok := h.healthClaimPolicy(id); !ok {
		writeExtensionResponseError(w, r, http.StatusConflict, "not_claimed_module", errHealthClaimNotModule)
		return
	}
	if h.opts.ClaimMigration == nil {
		writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "migration_unavailable",
			errors.New("health claim migration service is unavailable"))
		return
	}
	var req healthClaimRequest
	if !readExtensionJSON(w, r, &req) {
		return
	}
	if req.PreflightDigest == "" || req.Token == "" || req.OwnerAssurance == "" ||
		len(req.Token) < 32 || len(req.Token) > 256 || strings.TrimSpace(req.Token) != req.Token ||
		len(req.OwnerAssurance) < 8 || len(req.OwnerAssurance) > 512 {
		writeExtensionResponseError(w, r, http.StatusBadRequest, "owner_confirmation_required",
			errors.New("preflight digest and an explicit, bounded owner confirmation are required"))
		return
	}
	availableBytes, err := h.healthClaimAvailableBytes()
	if err != nil {
		writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "capacity_unavailable", err)
		return
	}
	input := db.HealthMigrationPreflightInput{AvailableBytes: availableBytes}
	if req.Backup != nil {
		input.Backup = *req.Backup
	}

	// Recompute the digest-bound report instead of trusting a client-supplied check list. This binds epoch, target,
	// manager, source digest and installation facts to the exact bytes the owner confirmed.
	view, err := h.buildHealthClaimView(r.Context(), id, true, input)
	if err != nil || view.Preflight == nil {
		h.writeHealthClaimError(w, r, err)
		return
	}
	if !view.Available {
		writeExtensionResponseError(w, r, http.StatusConflict, "preflight_failed",
			errors.New("the verified installation or preflight report is not ready for takeover"))
		return
	}
	report := *view.Preflight
	if !report.OK || report.Digest != req.PreflightDigest {
		writeExtensionResponseError(w, r, http.StatusConflict, "preflight_digest_mismatch",
			fmt.Errorf("preflight digest is stale or tampered; rerun preflight and confirm again"))
		return
	}

	ownership, err := h.opts.ClaimedModule.ModuleOwnershipSnapshot(r.Context())
	if err != nil {
		h.writeHealthClaimError(w, r, err)
		return
	}
	if ownership.State != modapi.ModuleOwnershipLegacy || ownership.Epoch != report.Epoch {
		writeExtensionResponseError(w, r, http.StatusConflict, "authority_changed",
			errors.New("ownership changed after preflight; rerun preflight"))
		return
	}
	confirmation := db.HealthMigrationConfirmation{
		Token: req.Token, OwnerAssurance: req.OwnerAssurance,
		ManagerID: report.ManagerID, Epoch: report.Epoch,
		SpaceID: report.Target.SpaceID, InstallationGeneration: report.Target.InstallationGeneration,
		PackageDigest: report.Target.PackageDigest, GrantsDigest: report.GrantsDigest,
		FormatVersion: report.FormatVersion, PreflightDigest: report.Digest,
	}
	migrationID := req.MigrationID
	if migrationID == "" {
		migrationID, err = healthclaim.NewMigrationID()
		if err != nil {
			h.writeHealthClaimError(w, r, err)
			return
		}
	}

	run, err := h.opts.ClaimMigration.FreezeAndBegin(r.Context(), report, confirmation, migrationID)
	if err != nil {
		h.writeClaimFailure(w, r, migrationID, err)
		return
	}
	if err := h.opts.ClaimMigration.Import(r.Context(), run.MigrationID); err != nil {
		h.writeClaimFailure(w, r, run.MigrationID, err)
		return
	}
	readback, err := h.opts.ClaimMigration.Verify(r.Context(), run.MigrationID)
	if err != nil {
		h.writeClaimFailure(w, r, run.MigrationID, err)
		return
	}
	digest := healthclaim.VerificationDigest(readback)
	authority, err := h.claimHealth(r.Context(), id, run.MigrationID, digest)
	if err != nil {
		h.writeClaimFailure(w, r, run.MigrationID, err)
		return
	}

	h.writeHealthClaimCompleted(w, r, authority, run.MigrationID)
}

func (h *Manager) healthClaimResume(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
	id := r.PathValue("id")
	if _, ok := h.healthClaimPolicy(id); !ok {
		writeExtensionResponseError(w, r, http.StatusConflict, "not_claimed_module", errHealthClaimNotModule)
		return
	}
	if h.opts.ClaimMigration == nil {
		writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "migration_unavailable",
			errors.New("health claim migration service is unavailable"))
		return
	}
	var req struct {
		MigrationID string `json:"migration_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", err)
		return
	}

	run, err := h.opts.ClaimMigration.Resume(r.Context(), req.MigrationID)
	if err != nil {
		h.writeHealthClaimError(w, r, err)
		return
	}
	if err := h.opts.ClaimMigration.Import(r.Context(), run.MigrationID); err != nil {
		h.writeClaimFailure(w, r, run.MigrationID, err)
		return
	}
	readback, err := h.opts.ClaimMigration.Verify(r.Context(), run.MigrationID)
	if err != nil {
		h.writeClaimFailure(w, r, run.MigrationID, err)
		return
	}
	authority, err := h.claimHealth(r.Context(), id, run.MigrationID, healthclaim.VerificationDigest(readback))
	if err != nil {
		h.writeClaimFailure(w, r, run.MigrationID, err)
		return
	}
	h.writeHealthClaimCompleted(w, r, authority, run.MigrationID)
}

func (h *Manager) claimHealth(ctx context.Context, id, migrationID string, digest [32]byte) (db.HealthAuthority, error) {
	return healthclaim.Commit(ctx, id, func(ctx context.Context) (db.HealthAuthority, error) {
		return h.opts.ClaimMigration.Claim(ctx, migrationID, digest)
	}, h.opts.ClaimedModule.ModuleOwnershipSnapshot, h.opts.EnableModule, h.opts.ModuleAliasesChanged, h.opts.MCPToolsChanged)
}

func (h *Manager) writeHealthClaimCompleted(w http.ResponseWriter, r *http.Request,
	authority db.HealthAuthority, migrationID string) {
	status, err := h.buildHealthClaimView(r.Context(), r.PathValue("id"), false,
		db.HealthMigrationPreflightInput{})
	if err != nil {
		// The claim committed; report the durable authority even if the follow-up read failed.
		writeExtensionJSON(w, r, map[string]any{
			"ok": true, "state": authority.State, "epoch": authority.Epoch,
			"migration_id": migrationID, "warning": err.Error(),
		})
		return
	}
	status.State, status.Epoch = authority.State, authority.Epoch
	status.Available = false
	// buildHealthClaimView re-reads CurrentRun after the commit. Do not overwrite it with the pre-claim run snapshot;
	// the response must show the latest CLAIMED phase and recomputed unavailable state.
	status.Recovery = nil
	status.Guidance = nil
	writeExtensionJSON(w, r, map[string]any{"ok": true, "claim": status})
}

func (h *Manager) healthClaimAbort(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
	id := r.PathValue("id")
	if _, ok := h.healthClaimPolicy(id); !ok {
		writeExtensionResponseError(w, r, http.StatusConflict, "not_claimed_module", errHealthClaimNotModule)
		return
	}
	if h.opts.ClaimMigration == nil {
		writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "migration_unavailable",
			errors.New("health claim migration service is unavailable"))
		return
	}
	var req struct {
		MigrationID string `json:"migration_id"`
	}
	if !readExtensionJSON(w, r, &req) {
		return
	}
	if req.MigrationID == "" {
		if run, err := h.opts.ClaimMigration.CurrentRun(r.Context()); err == nil && run != nil {
			req.MigrationID = run.MigrationID
		}
	}
	// An empty id is valid for the narrow crash window after FreezeHealthMigration but before BeginHealthMigration.
	// The service re-reads authority and refuses if an active run exists; it then safely restores LEGACY.
	manifest, err := h.opts.ClaimMigration.Abort(r.Context(), req.MigrationID)
	if err != nil {
		h.writeClaimFailure(w, r, req.MigrationID, err)
		return
	}
	writeExtensionJSON(w, r, map[string]any{
		"ok": true, "recovery": manifest, "guidance": healthclaim.RecoveryGuidance(manifest),
	})
}

func (h *Manager) writeClaimFailure(w http.ResponseWriter, r *http.Request, migrationID string, err error) {
	text := i18n.Localize(err, i18n.OfWriter(w).Or(i18n.FromRequest(r)))
	body := map[string]any{"error": text, "code": "health_claim_failed"}
	status := http.StatusConflict
	if migrationID != "" && h.opts.ClaimMigration != nil {
		if manifest, recoveryErr := h.opts.ClaimMigration.Recovery(r.Context(), migrationID); recoveryErr == nil {
			body["recovery"] = manifest
			body["guidance"] = healthclaim.RecoveryGuidance(manifest)
		}
	}
	writeCode(w, status, "health_claim_failed", text, body)
}

func (h *Manager) writeHealthClaimError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errHealthClaimNotModule):
		writeExtensionResponseError(w, r, http.StatusConflict, "not_claimed_module", err)
	case errors.Is(err, errHealthClaimAuthorityChanged):
		writeExtensionResponseError(w, r, http.StatusConflict, "authority_changed", err)
	case errors.Is(err, errHealthClaimMigrationUnavailable):
		writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "migration_unavailable", err)
	default:
		writeExtensionResponseError(w, r, http.StatusConflict, "health_claim_unavailable", err)
	}
}

var (
	errHealthClaimNotModule            = errors.New("extension does not own the Health claim module")
	errHealthClaimAuthorityChanged     = errors.New("health authority is not in the legacy state")
	errHealthClaimMigrationUnavailable = errors.New("health claim migration service is unavailable")
)
