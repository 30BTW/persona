package artifactapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
)

// StateDeps binds the owner page sign-in and page-data routes to the Hub's admission, link and token adapters.
// Admit authenticates the interactive owner device and has already written the error response when ok is false.
type StateDeps = stateDeps

type stateDeps struct {
	Admit func(w http.ResponseWriter, r *http.Request) (caller db.ArtifactHumanCaller, store *db.DB, ok bool)
	Err   func(w http.ResponseWriter, r *http.Request, status int, code, key string)

	Origin    func() string
	PublicURL func(rawToken string) string
	OpenLink  func(sealed string) (string, error)
	// HashToken hashes a raw capability token the same way the Hub's device tokens are stored.
	HashToken func(raw string) string
	// RandomHex mirrors the root helper: n random bytes hex-encoded, with the random-source error ignored.
	RandomHex func(n int) string
	// StateLimits returns the effective page-data quotas; only the four owner-facing fields are projected.
	StateLimits func() db.ArtifactStateLimits
}

// The owner's API for page sign-in and page data (#26565; docs/server/web-publishing.md "Owner API"). Like every
// owner artifact endpoint it admits only a live interactive owner device (Admit), runs on the center, and is
// forwarded there from an entry hub (isArtifactAPIRoute).

// RegisterStateRoutes mounts the owner page-session and page-data routes on the app API mux.
func RegisterStateRoutes(api *http.ServeMux, d StateDeps) {
	h := &stateRoutes{d: d}
	api.HandleFunc("POST /api/v1/artifacts/owner-session", h.mintOwnerSession)
	api.HandleFunc("POST /api/v1/artifacts/owner-sessions/revoke-all", h.revokeAllOwnerSessions)
	api.HandleFunc("GET /api/v1/artifacts/{id}/state", h.listState)
	api.HandleFunc("DELETE /api/v1/artifacts/{id}/state", h.clearState)
	api.HandleFunc("GET /api/v1/artifacts/{id}/state/item", h.getStateItem)
	api.HandleFunc("DELETE /api/v1/artifacts/{id}/state/item", h.deleteStateItem)
	api.HandleFunc("GET /api/v1/artifacts/{id}/state/export", h.exportState)
}

type stateRoutes struct {
	d StateDeps
}

// OwnerSessionResponse is POST /api/v1/artifacts/owner-session's body; the Hub root aliases it for its
// white-box mesh test.
type OwnerSessionResponse = ownerSessionResponse

type ownerSessionResponse struct {
	PublicURL      string    `json:"public_url"`
	ClaimURL       string    `json:"claim_url"`
	ClaimExpiresAt time.Time `json:"claim_expires_at"`
}

func (h *stateRoutes) artifactErr(w http.ResponseWriter, r *http.Request, status int, code, key string) {
	h.d.Err(w, r, status, code, key)
}

// mintOwnerSession signs a browser in as the owner of the owner's online page: {"artifact_id"} when the owner
// opens a page from Persona, {"return_to": "/s/<token>/…"} when a page's sign-in sent them here. It answers a
// one-time claim link on the publishing origin, valid for 60 seconds; opening it sets the owner cookie.
func (h *stateRoutes) mintOwnerSession(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	var in struct {
		ArtifactID string `json:"artifact_id"`
		ReturnTo   string `json:"return_to"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || (in.ArtifactID == "") == (in.ReturnTo == "") {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	origin := h.d.Origin()
	if origin == "" {
		h.artifactErr(w, r, http.StatusConflict, "disabled", "artifacts.disabled")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()
	var token, returnTo string
	if in.ArtifactID != "" {
		art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, in.ArtifactID)
		if errors.Is(err, db.ErrArtifactNotFound) {
			h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
			return
		}
		if err != nil {
			h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
			return
		}
		if !artifactrules.Online(art, now) {
			h.artifactErr(w, r, http.StatusConflict, "not_active", "artifacts.not_active")
			return
		}
		if token, err = h.d.OpenLink(art.TokenSealed); err != nil {
			h.artifactErr(w, r, http.StatusConflict, "link_key_unavailable", "artifacts.link_key_unavailable")
			return
		}
		returnTo = "/s/" + token + "/"
	} else {
		rest, ok := strings.CutPrefix(in.ReturnTo, "/s/")
		token, _, _ = strings.Cut(rest, "/")
		if !ok || !artifactrules.WellFormedToken(token) || !strings.HasPrefix(rest, token+"/") {
			h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
			return
		}
		art, err := s.GetArtifactByTokenHash(ctx, h.d.HashToken(token))
		if err != nil && !errors.Is(err, db.ErrArtifactNotFound) {
			h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
			return
		}
		if err != nil || art.Issuer != caller.Issuer || art.OwnerSubject != caller.OwnerSubject || !artifactrules.Online(art, now) {
			h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
			return
		}
		returnTo = artifactrules.ReturnTo(in.ReturnTo, token)
	}
	code, codeHash, err := NewToken()
	if err != nil {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	expires := now.Add(ownerClaimTTL)
	if err := s.CreateArtifactOwnerClaim(ctx, db.ArtifactOwnerClaim{
		SessionID:      "aos_" + h.d.RandomHex(16),
		Issuer:         caller.Issuer,
		OwnerSubject:   caller.OwnerSubject,
		CredentialID:   caller.CredentialID,
		ClaimCodeHash:  codeHash,
		ClaimExpiresAt: expires,
		ReturnTo:       returnTo,
		CreatedAt:      now,
	}); err != nil {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, ownerSessionResponse{
		PublicURL:      h.d.PublicURL(token),
		ClaimURL:       origin + "/s/" + token + "/__persona/claim?c=" + url.QueryEscape(code),
		ClaimExpiresAt: expires,
	})
}

const ownerClaimTTL = 60 * time.Second

// revokeAllOwnerSessions signs every browser out of the owner's pages at once.
func (h *stateRoutes) revokeAllOwnerSessions(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	n, err := s.RevokeAllArtifactOwnerSessions(ctx, caller.Issuer, caller.OwnerSubject, time.Now().UTC())
	if err != nil {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, map[string]int64{"revoked": n})
}

func (h *stateRoutes) writeOwnerStateErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, db.ErrArtifactNotFound):
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
	case errors.Is(err, db.ErrArtifactStateConflict):
		h.artifactErr(w, r, http.StatusConflict, "revision_conflict", "artifacts.revision_conflict")
	case errors.Is(err, db.ErrArtifactStateInvalidKey), errors.Is(err, db.ErrArtifactStateInvalidScope):
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
	default:
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
	}
}

func stateScopeParam(q url.Values, allowAll bool) (string, bool) {
	return artifactrules.ParseStateScope(q, allowAll)
}

type stateUsageDTO struct {
	MineBytes        int64 `json:"mine_bytes"`
	MineKeys         int   `json:"mine_keys"`
	PublicReadBytes  int64 `json:"public_read_bytes"`
	PublicReadKeys   int   `json:"public_read_keys"`
	GuestAppendBytes int64 `json:"guest_append_bytes"`
	GuestAppendKeys  int   `json:"guest_append_keys"`
}

func stateUsageOf(u db.ArtifactStateUsage) stateUsageDTO {
	return stateUsageDTO{MineBytes: u.MineBytes, MineKeys: u.MineKeys, PublicReadBytes: u.PublicReadBytes,
		PublicReadKeys: u.PublicReadKeys, GuestAppendBytes: u.GuestAppendBytes, GuestAppendKeys: u.GuestAppendKeys}
}

type stateLimitsDTO struct {
	MaxValueBytes int   `json:"max_value_bytes"`
	MaxPageBytes  int64 `json:"max_page_bytes"`
	MaxPageKeys   int   `json:"max_page_keys"`
	MaxOwnerBytes int64 `json:"max_owner_bytes"`
}

type ownerStateListResponse struct {
	artifactrules.StateListDTO
	Usage      stateUsageDTO  `json:"usage"`
	OwnerBytes int64          `json:"owner_bytes"`
	Limits     stateLimitsDTO `json:"limits"`
	Locked     bool           `json:"locked"`
}

// listState pages through one scope of a page's data for the owner's data panel, for pages online,
// expired or taken offline alike, with the page's usage, the owner's total and the limits.
func (h *stateRoutes) listState(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if q.Get("scope") == "" {
		q.Set("scope", db.ArtifactStateMine)
	}
	scope, okScope := stateScopeParam(q, false)
	opts, okList := artifactrules.ParseStateList(q)
	if !okScope || !okList {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	id := r.PathValue("id")
	art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, id)
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	page, err := s.ListArtifactState(ctx, caller.Issuer, caller.OwnerSubject, id, scope, opts)
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	usage, err := s.ArtifactStateUsageFor(ctx, caller.Issuer, caller.OwnerSubject, id)
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	ownerBytes, _, err := s.ArtifactStateTotals(ctx, caller.Issuer, caller.OwnerSubject)
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	limits := h.d.StateLimits()
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, ownerStateListResponse{
		StateListDTO: artifactrules.StateListOf(page, true),
		Usage:        stateUsageOf(usage),
		OwnerBytes:   ownerBytes,
		Limits:       stateLimitsDTO{MaxValueBytes: limits.MaxValueBytes, MaxPageBytes: limits.MaxPageBytes, MaxPageKeys: limits.MaxPageKeys, MaxOwnerBytes: limits.MaxOwnerBytes},
		Locked:       art.OwnerStateLocked,
	})
}

func (h *stateRoutes) getStateItem(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	scope, okScope := stateScopeParam(r.URL.Query(), false)
	key, okKey := artifactrules.StateKeyParam(r)
	if !okScope || !okKey {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	it, found, err := s.GetArtifactState(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"), scope, key)
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	if !found {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, map[string]artifactrules.StateItemDTO{"item": artifactrules.StateItemOf(it, true)})
}

// deleteStateItem deletes one key from the data panel; the read-only lock does not stop the owner.
func (h *stateRoutes) deleteStateItem(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	scope, okScope := stateScopeParam(r.URL.Query(), false)
	key, okKey := artifactrules.StateKeyParam(r)
	ifMatch, okMatch := artifactrules.ParseIfMatch(r)
	if !okScope || !okKey || !okMatch {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	deleted, err := s.DeleteArtifactState(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"), db.ArtifactStateDelete{
		Scope: scope, Key: key, IfMatch: ifMatch, By: db.ArtifactStateByOwnerApp, Now: time.Now().UTC(),
	})
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, map[string]bool{"deleted": deleted})
}

// clearState deletes a page's data in one scope (?scope=mine|public-read|guest-append) or all (?scope=all).
func (h *stateRoutes) clearState(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	scope, okScope := stateScopeParam(r.URL.Query(), true)
	if !okScope {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	n, err := s.ClearArtifactState(ctx, caller.Issuer, caller.OwnerSubject, r.PathValue("id"), scope, time.Now().UTC())
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, map[string]int{"deleted": n})
}

// stateExportFormat names the export file's format.
const stateExportFormat = "persona.artifact.state.v1"

type stateExportEntry struct {
	Value     json.RawMessage `json:"value"`
	Rev       int64           `json:"rev"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by"`
}

type stateExport struct {
	Format     string                                 `json:"format"`
	ArtifactID string                                 `json:"artifact_id"`
	Title      string                                 `json:"title"`
	Version    int                                    `json:"version"`
	ExportedAt time.Time                              `json:"exported_at"`
	Scopes     map[string]map[string]stateExportEntry `json:"scopes"`
}

// exportState downloads a page's data as JSON (?scope=all|mine|public-read|guest-append): the page's title and
// version and the values by scope, never its link, cookies or tokens.
func (h *stateRoutes) exportState(w http.ResponseWriter, r *http.Request) {
	caller, s, ok := h.d.Admit(w, r)
	if !ok {
		return
	}
	scope, okScope := stateScopeParam(r.URL.Query(), true)
	if !okScope {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id := r.PathValue("id")
	art, err := s.GetArtifactForOwner(ctx, caller.Issuer, caller.OwnerSubject, id)
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	items, err := s.ExportArtifactState(ctx, caller.Issuer, caller.OwnerSubject, id, scope)
	if err != nil {
		h.writeOwnerStateErr(w, r, err)
		return
	}
	out := stateExport{
		Format: stateExportFormat, ArtifactID: art.ArtifactID, Title: art.Title, Version: art.CurrentVersion,
		ExportedAt: time.Now().UTC(), Scopes: map[string]map[string]stateExportEntry{},
	}
	for _, sc := range []string{db.ArtifactStateMine, db.ArtifactStatePublicRead, db.ArtifactStateGuestAppend} {
		if scope == "" || scope == sc {
			out.Scopes[sc] = map[string]stateExportEntry{}
		}
	}
	for _, it := range items {
		out.Scopes[it.Scope][it.Key] = stateExportEntry{Value: it.Value, Rev: it.Revision, UpdatedAt: it.UpdatedAt.UTC(), UpdatedBy: it.UpdatedBy}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="page-data-`+art.ArtifactID+`.json"`)
	apierr.WriteJSON(w, out)
}
