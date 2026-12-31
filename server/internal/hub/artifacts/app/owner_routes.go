package artifactapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
)

// Limits is the artifact storage, page-state and request quota configuration. Its defaults and effective merge
// live in this package; the Hub config aliases the same record for config-file parsing and the admin projection.
type Limits = limits

// Deps binds the owner HTTP routes to the Hub's admission, persistence, presentation and settlement adapters.
// Admit returns the concrete Postgres handle the owner queries use; every command runs with the request context and
// the admitted caller's issuer and owner subject.
type Deps = deps

type deps struct {
	// Admit authenticates the interactive owner device and returns its caller and store. It has already written the
	// error response when ok is false.
	Admit func(w http.ResponseWriter, r *http.Request) (caller db.ArtifactHumanCaller, store *db.DB, ok bool)
	// Err writes the stable artifact error envelope in the request's language.
	Err func(w http.ResponseWriter, r *http.Request, status int, code, key string)

	Origin       func() string
	Limits       func() Limits
	BundleLimits func(Limits) artifactrules.Limits
	// Config reads the current publishing mode, default network and default download policy for one request.
	Config       func() (mode, defaultNetwork string, defaultAllowDownloads bool)
	Paused       func() bool
	Options      func() DraftOptions
	Presenter    func() *Presenter
	Blobs        func() *Blobs
	OpenLink     func(sealed string) (string, error)
	PublicURL    func(rawToken string) string
	StateUsage   func(ctx context.Context, store *db.DB, art db.PublishedArtifact, dto ArtifactDTO) ArtifactDTO
	ClearViews   func(artifactID string)
	DraftSettled func(draft db.PublishedArtifactDraft, status, artifactID string, version int, autoUpdate bool, url string, expiresAt *time.Time)
}

type artifactConfigResponse struct {
	Enabled               bool   `json:"enabled"`
	PublicOrigin          string `json:"public_origin"`
	Mode                  string `json:"mode"`
	DefaultNetwork        string `json:"default_network"`
	DefaultAllowDownloads bool   `json:"default_allow_downloads"`
	DefaultExpiryDays     int    `json:"default_expiry_days"`
	GloballyPaused        bool   `json:"globally_paused"`
	Limits                Limits `json:"limits"`
}

type artifactListResponse struct {
	Artifacts      []ArtifactDTO `json:"artifacts"`
	GloballyPaused bool          `json:"globally_paused"`
}

type artifactSingleResponse struct {
	Artifact ArtifactDTO `json:"artifact"`
}

type artifactPermanentDeleteResponse struct {
	ArtifactID string `json:"artifact_id"`
	Deleted    bool   `json:"deleted"`
	AuditID    string `json:"audit_id"`
}

type artifactLinkResponse struct {
	URL string `json:"url"`
}

type artifactVersionsResponse struct {
	Versions []VersionDTO `json:"versions"`
}

type artifactPreviewTokenResponse struct {
	PreviewURL string    `json:"preview_url"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type artifactDraftListResponse struct {
	Drafts []DraftDTO `json:"drafts"`
}

type artifactDraftDetailResponse struct {
	Draft      DraftDTO `json:"draft"`
	PreviewURL string   `json:"preview_url"`
}

type artifactDraftSingleResponse struct {
	Draft DraftDTO `json:"draft"`
}

// ConfigResponse is GET /api/v1/artifacts/config's body; the Hub root aliases it for its white-box tests.
type ConfigResponse = artifactConfigResponse

// ListResponse is GET /api/v1/artifacts's body.
type ListResponse = artifactListResponse

// SingleResponse is the one-artifact envelope returned by get, restore, update, revoke, republish and publish.
type SingleResponse = artifactSingleResponse

// VersionsResponse is GET /api/v1/artifacts/{id}/versions's body.
type VersionsResponse = artifactVersionsResponse

// DraftListResponse is GET /api/v1/artifact-drafts's body.
type DraftListResponse = artifactDraftListResponse

// DraftDetailResponse is the draft-with-preview envelope returned by get and create.
type DraftDetailResponse = artifactDraftDetailResponse

// RegisterRoutes mounts the signed-in owner console's artifact and draft API on the app API mux. The page-state
// and owner-session routes are mounted by RegisterStateRoutes, and the administrator routes by RegisterAdminRoutes.
func RegisterRoutes(api *http.ServeMux, d Deps) {
	h := &ownerRoutes{d: d}
	api.HandleFunc("GET /api/v1/artifacts/config", h.getArtifactsConfig)
	api.HandleFunc("GET /api/v1/artifacts", h.listArtifacts)
	api.HandleFunc("GET /api/v1/artifact-drafts", h.listArtifactDrafts)
	api.HandleFunc("POST /api/v1/artifact-drafts", h.createArtifactDraft)
	api.HandleFunc("GET /api/v1/artifact-drafts/{draft_id}", h.getArtifactDraft)
	api.HandleFunc("POST /api/v1/artifact-drafts/{draft_id}/publish", h.publishArtifactDraft)
	api.HandleFunc("POST /api/v1/artifact-drafts/{draft_id}/decline", h.declineArtifactDraft)
	api.HandleFunc("GET /api/v1/artifacts/{id}", h.getArtifact)
	api.HandleFunc("GET /api/v1/artifacts/{id}/link", h.getArtifactLink)
	api.HandleFunc("GET /api/v1/artifacts/{id}/versions", h.listArtifactVersions)
	api.HandleFunc("POST /api/v1/artifacts/{id}/restore", h.restoreArtifactVersion)
	api.HandleFunc("PATCH /api/v1/artifacts/{id}", h.updateArtifact)
	api.HandleFunc("DELETE /api/v1/artifacts/{id}", h.revokeArtifact)
	api.HandleFunc("POST /api/v1/artifacts/{id}/permanent-delete", h.permanentDeleteArtifact)
	api.HandleFunc("POST /api/v1/artifacts/{id}/republish", h.republishArtifact)
	api.HandleFunc("POST /api/v1/artifacts/{id}/preview-token", h.mintArtifactPreviewToken)
}

type ownerRoutes struct {
	d Deps
}

func (h *ownerRoutes) artifactErr(w http.ResponseWriter, r *http.Request, status int, code, key string) {
	h.d.Err(w, r, status, code, key)
}

func (h *ownerRoutes) writeArtifactMutationErr(w http.ResponseWriter, r *http.Request, err error) {
	WriteMutationError(w, r, err, h.d.Err)
}

// WriteMutationError maps a draft/page command failure to its stable status, code and localized message. fail is the
// Hub's artifact error writer, which attaches the request language and no-store header.
func WriteMutationError(w http.ResponseWriter, r *http.Request, err error, fail func(http.ResponseWriter, *http.Request, int, string, string)) {
	if bundleErr, ok := BundleValidation(err); ok {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_bundle", bundleErr)
		return
	}
	switch {
	case errors.Is(err, ErrInvalidRequest):
		fail(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
	case errors.Is(err, ErrInvalidExpiry):
		fail(w, r, http.StatusBadRequest, "invalid_expiry", "artifacts.invalid_expiry")
	case errors.Is(err, db.ErrOwnerAdmission):
		fail(w, r, http.StatusForbidden, "human_owner_required", "artifacts.human_owner_required")
	case errors.Is(err, db.ErrArtifactNotFound):
		fail(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
	case errors.Is(err, db.ErrArtifactDraftChanged):
		fail(w, r, http.StatusConflict, "draft_changed", "artifacts.draft_changed")
	case errors.Is(err, db.ErrArtifactRevisionConflict):
		fail(w, r, http.StatusConflict, "revision_conflict", "artifacts.revision_conflict")
	case errors.Is(err, db.ErrArtifactQuotaExceeded):
		fail(w, r, http.StatusConflict, "quota_exceeded", "artifacts.quota_exceeded")
	case errors.Is(err, db.ErrArtifactNotActive):
		fail(w, r, http.StatusConflict, "not_active", "artifacts.not_active")
	case errors.Is(err, db.ErrArtifactInvalidState):
		fail(w, r, http.StatusConflict, "invalid_state", "artifacts.invalid_state")
	case errors.Is(err, db.ErrArtifactNotRevoked):
		fail(w, r, http.StatusConflict, "not_revoked", "artifacts.not_revoked")
	default:
		fail(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
	}
}

// WithStateUsage fills a page's stored-data totals into its DTO (zero when they cannot be read).
func WithStateUsage(ctx context.Context, s *db.DB, a db.PublishedArtifact, dto ArtifactDTO) ArtifactDTO {
	if u, err := s.ArtifactStateUsageFor(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID); err == nil {
		dto.StateBytes, dto.StateKeyCount = u.TotalBytes(), u.TotalKeys()
	}
	return dto
}

func (h *ownerRoutes) getArtifactsConfig(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.d.Admit(w, r); !ok {
		return
	}
	origin := h.d.Origin()
	limits := h.d.Limits()
	mode, defNet, defDL := h.d.Config()
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactConfigResponse{
		Enabled:               origin != "",
		PublicOrigin:          origin,
		Mode:                  mode,
		DefaultNetwork:        defNet,
		DefaultAllowDownloads: defDL,
		DefaultExpiryDays:     7,
		GloballyPaused:        h.d.Paused(),
		Limits:                limits,
	})
}

func (h *ownerRoutes) listArtifacts(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	rows, err := s.ListArtifactsForOwner(ctx, caller.Issuer, caller.OwnerSubject)
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	now := time.Now().UTC()
	usages, _ := s.ArtifactStateUsagesForOwner(ctx, caller.Issuer, caller.OwnerSubject)
	out := make([]ArtifactDTO, 0, len(rows))
	for _, a := range rows {
		dto := h.d.Presenter().Artifact(a, false, now)
		if u, ok := usages[a.ArtifactID]; ok {
			dto.StateBytes, dto.StateKeyCount = u.TotalBytes(), u.TotalKeys()
		}
		out = append(out, dto)
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactListResponse{
		Artifacts:      out,
		GloballyPaused: h.d.Paused(),
	})
}

func (h *ownerRoutes) getArtifact(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"))
	if errors.Is(err, db.ErrArtifactNotFound) {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactSingleResponse{Artifact: h.d.StateUsage(ctx, s, art, h.d.Presenter().Artifact(art, true, time.Now().UTC()))})
}

func (h *ownerRoutes) getArtifactLink(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"))
	if errors.Is(err, db.ErrArtifactNotFound) {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	now := time.Now().UTC()
	if art.Status != "active" || (art.ExpiresAt != nil && !art.ExpiresAt.After(now)) {
		h.artifactErr(w, r, http.StatusConflict, "not_active", "artifacts.not_active")
		return
	}
	rawTok, err := h.d.OpenLink(art.TokenSealed)
	if err != nil {
		h.artifactErr(w, r, http.StatusConflict, "link_key_unavailable", "artifacts.link_key_unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactLinkResponse{URL: h.d.PublicURL(rawTok)})
}

func (h *ownerRoutes) listArtifactVersions(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out, err := NewOwnerPages(s, h.d.Options()).ListVersions(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"))
	if errors.Is(err, db.ErrArtifactNotFound) {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactVersionsResponse{Versions: out})
}

func (h *ownerRoutes) restoreArtifactVersion(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	var in struct {
		Version          int   `json:"version"`
		ExpectedRevision int64 `json:"expected_revision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || in.Version <= 0 || in.ExpectedRevision <= 0 {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	art, err := NewOwnerPages(s, h.d.Options()).Restore(ctx,
		caller.Issuer, caller.OwnerSubject, caller.CredentialID, r.PathValue("id"), in.Version, in.ExpectedRevision, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactSingleResponse{Artifact: h.d.StateUsage(ctx, s, art, h.d.Presenter().Artifact(art, false, now))})
}

func (h *ownerRoutes) updateArtifact(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	var in UpdateInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	art, err := NewOwnerPages(s, h.d.Options()).Update(ctx,
		caller.Issuer, caller.OwnerSubject, caller.CredentialID, r.PathValue("id"), in, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactSingleResponse{Artifact: h.d.StateUsage(ctx, s, art, h.d.Presenter().Artifact(art, false, now))})
}

func (h *ownerRoutes) revokeArtifact(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	var in struct {
		ExpectedRevision int64 `json:"expected_revision"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
			return
		}
	}
	if in.ExpectedRevision <= 0 {
		if q := r.URL.Query().Get("expected_revision"); q != "" {
			if n, err := strconv.ParseInt(q, 10, 64); err == nil {
				in.ExpectedRevision = n
			}
		}
	}
	if in.ExpectedRevision <= 0 {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	art, err := NewOwnerPages(s, h.d.Options()).Revoke(ctx,
		caller.Issuer, caller.OwnerSubject, caller.CredentialID, r.PathValue("id"), in.ExpectedRevision, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactSingleResponse{Artifact: h.d.StateUsage(ctx, s, art, h.d.Presenter().Artifact(art, false, now))})
}

func (h *ownerRoutes) permanentDeleteArtifact(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	var in struct {
		ExpectedRevision int64 `json:"expected_revision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || in.ExpectedRevision <= 0 {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	res, err := NewOwnerPages(s, h.d.Options()).PermanentDelete(ctx,
		caller.Issuer, caller.OwnerSubject, caller.CredentialID, r.PathValue("id"), in.ExpectedRevision, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	h.d.ClearViews(res.ArtifactID)
	for _, draft := range res.RevokedDrafts {
		h.d.DraftSettled(draft, "withdrawn", "", 0, false, "", nil)
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactPermanentDeleteResponse{
		ArtifactID: res.ArtifactID,
		Deleted:    true,
		AuditID:    strconv.FormatInt(res.AuditID, 10),
	})
}

func (h *ownerRoutes) republishArtifact(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	if h.d.Origin() == "" {
		h.artifactErr(w, r, http.StatusConflict, "disabled", "artifacts.disabled")
		return
	}
	var in struct {
		ExpectedRevision int64 `json:"expected_revision"`
		ExpiresInDays    *int  `json:"expires_in_days,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || in.ExpectedRevision <= 0 {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	days := 7
	if in.ExpiresInDays != nil {
		days = *in.ExpiresInDays
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	art, publicURL, err := NewOwnerPages(s, h.d.Options()).Republish(ctx,
		caller.Issuer, caller.OwnerSubject, caller.CredentialID, r.PathValue("id"), in.ExpectedRevision, days, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	dto := h.d.StateUsage(ctx, s, art, h.d.Presenter().Artifact(art, false, now))
	dto.URL = publicURL
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactSingleResponse{Artifact: dto})
}

func (h *ownerRoutes) mintArtifactPreviewToken(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	if h.d.Origin() == "" {
		h.artifactErr(w, r, http.StatusConflict, "disabled", "artifacts.disabled")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	previewURL, err := NewOwnerPages(s, h.d.Options()).Preview(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"), now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactPreviewTokenResponse{PreviewURL: previewURL, ExpiresAt: now.Add(ArtifactPreviewTTL)})
}

func (h *ownerRoutes) listArtifactDrafts(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out, err := ListOwnerDrafts(ctx, s, h.d.Presenter(), caller.Issuer, caller.OwnerSubject, time.Now().UTC())
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactDraftListResponse{Drafts: out})
}

func (h *ownerRoutes) getArtifactDraft(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	dto, previewURL, err := GetOwnerDraft(ctx, s, h.d.Presenter(), h.d.Options(),
		caller.Issuer, caller.OwnerSubject, r.PathValue("draft_id"), time.Now().UTC())
	if errors.Is(err, db.ErrArtifactNotFound) {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactDraftDetailResponse{Draft: dto, PreviewURL: previewURL})
}

func (h *ownerRoutes) createArtifactDraft(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	if h.d.Origin() == "" {
		h.artifactErr(w, r, http.StatusConflict, "disabled", "artifacts.disabled")
		return
	}
	limits := h.d.Limits()
	maxBody := limits.MaxSiteBytes + (1 << 20)
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))

	q := r.URL.Query()
	reuseDraftID := strings.TrimSpace(q.Get("draft_id"))
	title := strings.TrimSpace(q.Get("title"))
	hasSummary := q.Has("summary")
	summary := strings.TrimSpace(q.Get("summary"))
	netLevel := strings.ToLower(strings.TrimSpace(q.Get("network")))
	targetID := strings.TrimSpace(q.Get("target_artifact_id"))
	_, _, allowDL := h.d.Config()
	hasAllowDL := false
	if rawDL := strings.TrimSpace(q.Get("allow_downloads")); rawDL != "" {
		if parsed, err := strconv.ParseBool(rawDL); err == nil {
			allowDL = parsed
			hasAllowDL = true
		}
	}
	suggestedDays := 7
	hasExpiry := false
	if rawDays := strings.TrimSpace(q.Get("expires_in_days")); rawDays != "" {
		if n, err := strconv.Atoi(rawDays); err == nil {
			suggestedDays = n
			hasExpiry = true
		}
	}

	var files []artifactrules.File
	switch ct {
	case "application/zip", "application/x-zip-compressed":
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			h.artifactErr(w, r, http.StatusRequestEntityTooLarge, "site_too_large", "artifacts.site_too_large")
			return
		}
		files, err = artifactrules.ExtractZip(raw, h.d.BundleLimits(limits))
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_bundle", err)
			return
		}
	case "text/html":
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limits.MaxFileBytes+1))
		if err != nil || int64(len(raw)) > limits.MaxFileBytes {
			h.artifactErr(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "artifacts.file_too_large")
			return
		}
		files = []artifactrules.File{artifactrules.NewFile("index.html", "", raw)}
	case "application/json", "":
		var in struct {
			DraftID             string  `json:"draft_id"`
			Title               string  `json:"title"`
			Summary             *string `json:"summary"`
			NetworkLevel        string  `json:"network_level"`
			AllowDownloads      *bool   `json:"allow_downloads"`
			TargetArtifactID    string  `json:"target_artifact_id"`
			SuggestedExpiryDays *int    `json:"suggested_expiry_days"`
			HTML                string  `json:"html"`
			Files               []struct {
				Path          string `json:"path"`
				ContentBase64 string `json:"content_base64"`
				ContentText   string `json:"content_text"`
			} `json:"files"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody*2)).Decode(&in); err != nil {
			h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
			return
		}
		if strings.TrimSpace(in.DraftID) != "" {
			reuseDraftID = strings.TrimSpace(in.DraftID)
		}
		if strings.TrimSpace(in.Title) != "" {
			title = strings.TrimSpace(in.Title)
		}
		if in.Summary != nil {
			summary = strings.TrimSpace(*in.Summary)
			hasSummary = true
		}
		if strings.TrimSpace(in.NetworkLevel) != "" {
			netLevel = strings.ToLower(strings.TrimSpace(in.NetworkLevel))
		}
		if in.AllowDownloads != nil {
			allowDL = *in.AllowDownloads
			hasAllowDL = true
		}
		if strings.TrimSpace(in.TargetArtifactID) != "" {
			targetID = strings.TrimSpace(in.TargetArtifactID)
		}
		if in.SuggestedExpiryDays != nil {
			suggestedDays = *in.SuggestedExpiryDays
			hasExpiry = true
		}
		if len(in.Files) > 0 {
			for _, f := range in.Files {
				var data []byte
				if f.ContentBase64 != "" {
					var err error
					data, err = base64.StdEncoding.DecodeString(f.ContentBase64)
					if err != nil {
						h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
						return
					}
				} else {
					data = []byte(f.ContentText)
				}
				files = append(files, artifactrules.NewFile(f.Path, "", data))
			}
		} else if in.HTML != "" {
			files = []artifactrules.File{artifactrules.NewFile("index.html", "", []byte(in.HTML))}
		}
	default:
		h.artifactErr(w, r, http.StatusUnsupportedMediaType, "invalid_request", "artifacts.invalid_request")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	now := time.Now().UTC()
	draft, target, previewURL, updated, err := CreateOwnerDraft(
		ctx, s, s, h.d.Blobs(), h.d.Presenter(), h.d.Options(),
		caller.Issuer, caller.OwnerSubject, caller.CredentialID,
		OwnerDraftInput{
			DraftID:             reuseDraftID,
			TargetArtifactID:    targetID,
			Title:               title,
			Summary:             summary,
			NetworkLevel:        netLevel,
			AllowDownloads:      allowDL,
			SuggestedExpiryDays: suggestedDays,
			HasSummary:          hasSummary,
			HasAllowDownloads:   hasAllowDL,
			HasExpiry:           hasExpiry,
			Files:               files,
		}, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	dto := h.d.Presenter().Draft(draft, true)
	if target != nil {
		if target.ExpiresAt != nil {
			dto.CurrentExpiresAt = *target.ExpiresAt
		}
		dto.CurrentExpiryLongTerm = target.ExpiresAt == nil
	}
	statusCode := http.StatusCreated
	if updated {
		statusCode = http.StatusOK
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(artifactDraftDetailResponse{Draft: dto, PreviewURL: previewURL})
}

func (h *ownerRoutes) publishArtifactDraft(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	if h.d.Origin() == "" {
		h.artifactErr(w, r, http.StatusConflict, "disabled", "artifacts.disabled")
		return
	}
	var in struct {
		ExpectedRevision int64  `json:"expected_revision"`
		ContentSHA256    string `json:"content_sha256"`
		Confirmed        bool   `json:"confirmed"`
		ExpiresInDays    *int   `json:"expires_in_days,omitempty"`
		AutoUpdate       bool   `json:"auto_update"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil ||
		!in.Confirmed || in.ExpectedRevision <= 0 || strings.TrimSpace(in.ContentSHA256) == "" {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	now := time.Now().UTC()
	draftBefore, art, publicURL, err := PublishOwnerDraft(ctx, s, h.d.Options(),
		caller.Issuer, caller.OwnerSubject, caller.CredentialID, r.PathValue("draft_id"),
		in.ExpectedRevision, in.ContentSHA256, in.ExpiresInDays, in.AutoUpdate, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	dto := h.d.StateUsage(ctx, s, art, h.d.Presenter().Artifact(art, false, now))
	if publicURL != "" {
		dto.URL = publicURL
	}
	h.d.DraftSettled(draftBefore, "published", art.ArtifactID, art.CurrentVersion, art.AutoUpdateEnabled, dto.URL, art.ExpiresAt)
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactSingleResponse{Artifact: dto})
}

func (h *ownerRoutes) declineArtifactDraft(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	var in struct {
		ExpectedRevision int64 `json:"expected_revision"`
	}
	raw, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	draft, err := s.DeclineArtifactDraftForOwner(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("draft_id"), in.ExpectedRevision, caller.CredentialID, now)
	if err != nil {
		h.writeArtifactMutationErr(w, r, err)
		return
	}
	h.d.DraftSettled(draft, "declined", "", 0, false, "", nil)
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, artifactDraftSingleResponse{Draft: h.d.Presenter().Draft(draft, false)})
}
