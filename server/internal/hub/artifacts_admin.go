package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Hub) adminArtifactRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/admin/artifacts", h.adminListArtifacts)
	mux.HandleFunc("PUT /api/v1/admin/artifacts/pause", h.adminSetArtifactsPause)
	mux.HandleFunc("POST /api/v1/admin/artifacts/{id}/revoke", h.adminRevokeArtifact)
}

// adminArtifactDTO intentionally omits url, token, token_hash, and token_sealed:
// Hub administrators can manage availability without ever seeing published links.
type adminArtifactDTO struct {
	ArtifactID        string     `json:"artifact_id"`
	OwnerSubject      string     `json:"owner_subject"`
	OwnerLabel        string     `json:"owner_label,omitempty"`
	Title             string     `json:"title"`
	Status            string     `json:"status"`
	Expired           bool       `json:"expired"`
	CurrentVersion    int        `json:"current_version"`
	Revision          int64      `json:"revision"`
	NetworkLevel      string     `json:"network_level"`
	AllowDownloads    bool       `json:"allow_downloads"`
	TotalBytes        int64      `json:"total_bytes"`
	FileCount         int        `json:"file_count"`
	AutoUpdateEnabled bool       `json:"auto_update_enabled"`
	ViewCount         int64      `json:"view_count"`
	LastViewedAt      *time.Time `json:"last_viewed_at,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	RevokedAt         *time.Time `json:"revoked_at,omitempty"`
	RevokedByKind     string     `json:"revoked_by_kind,omitempty"`
	RevokedReason     string     `json:"revoked_reason,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

type adminArtifactsListResponse struct {
	Enabled        bool                  `json:"enabled"`
	PublicOrigin   string                `json:"public_origin"`
	Mode           string                `json:"mode"`
	DefaultNetwork string                `json:"default_network"`
	Paused         bool                  `json:"paused"`
	PauseReason    string                `json:"pause_reason"`
	PauseUpdatedAt *time.Time            `json:"pause_updated_at"`
	StorageBytes   int64                 `json:"storage_bytes"`
	BlobCount      int64                 `json:"blob_count"`
	Limits         ArtifactsLimitsConfig `json:"limits"`
	Artifacts      []adminArtifactDTO    `json:"artifacts"`
}

type adminArtifactsPauseResponse struct {
	Paused         bool      `json:"paused"`
	PauseReason    string    `json:"pause_reason"`
	PauseUpdatedAt time.Time `json:"pause_updated_at"`
}

type adminArtifactRevokeResponse struct {
	ArtifactID string `json:"artifact_id"`
	Status     string `json:"status"`
	Reason     string `json:"reason"`
}

func (h *Hub) adminListArtifacts(w http.ResponseWriter, r *http.Request) {
	if h.memberRefuses(w) {
		return
	}
	if _, ok := h.adminSession(w, r); !ok {
		return
	}
	s, ok := h.artifactStore()
	if !ok {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	rows, err := s.AdminListArtifacts(ctx, h.hubID(), 500)
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	storageBytes, blobCount, _ := s.ArtifactBlobStorageStats(ctx)

	labelBySub := map[string]string{}
	if auth := h.ownerAuthStore(); auth != nil && h.hubID() != "" {
		if subs, err := auth.OwnerSubjects(ctx, h.hubID()); err == nil {
			for _, sub := range subs {
				labelBySub[sub.Subject] = sub.Label
			}
		}
	}

	var pauseState artifactPauseSetting
	if h.store != nil {
		_, _ = h.store.Setting(ctx, artifactGlobalPauseSetting, &pauseState)
	}
	pauseState.Paused = h.artifacts.paused.Load()

	now := time.Now().UTC()
	out := make([]adminArtifactDTO, 0, len(rows))
	for _, row := range rows {
		expired := row.Status == "active" && row.ExpiresAt != nil && !row.ExpiresAt.After(now)
		out = append(out, adminArtifactDTO{
			ArtifactID:        row.ArtifactID,
			OwnerSubject:      row.OwnerSubject,
			OwnerLabel:        labelBySub[row.OwnerSubject],
			Title:             row.Title,
			Status:            row.Status,
			Expired:           expired,
			CurrentVersion:    row.CurrentVersion,
			Revision:          row.Revision,
			NetworkLevel:      row.NetworkLevel,
			AllowDownloads:    row.AllowDownloads,
			TotalBytes:        row.TotalBytes,
			FileCount:         row.FileCount,
			AutoUpdateEnabled: row.AutoUpdateEnabled,
			ViewCount:         row.ViewCount,
			LastViewedAt:      row.LastViewedAt,
			ExpiresAt:         row.ExpiresAt,
			RevokedAt:         row.RevokedAt,
			RevokedByKind:     row.RevokedByKind,
			RevokedReason:     row.RevokedReason,
			CreatedAt:         row.CreatedAt,
			UpdatedAt:         row.UpdatedAt,
		})
	}

	origin := h.artifactsOrigin()
	var mode, defNet string
	if h.cfg != nil && h.cfg.Artifacts != nil {
		mode = h.cfg.Artifacts.effectiveMode()
		defNet = h.cfg.Artifacts.effectiveDefaultNetwork()
	} else {
		mode = artifactModePath
		defNet = artifactNetStandard
	}
	var pauseUpdatedAt *time.Time
	if !pauseState.UpdatedAt.IsZero() {
		t := pauseState.UpdatedAt
		pauseUpdatedAt = &t
	}
	writeJSON(w, adminArtifactsListResponse{
		Enabled:        origin != "",
		PublicOrigin:   origin,
		Mode:           mode,
		DefaultNetwork: defNet,
		Paused:         pauseState.Paused,
		PauseReason:    pauseState.Reason,
		PauseUpdatedAt: pauseUpdatedAt,
		StorageBytes:   storageBytes,
		BlobCount:      blobCount,
		Limits:         h.artifactLimits(),
		Artifacts:      out,
	})
}

func (h *Hub) adminSetArtifactsPause(w http.ResponseWriter, r *http.Request) {
	if h.memberRefuses(w) {
		return
	}
	sess, ok := h.adminSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Paused bool   `json:"paused"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if len(reason) > 500 {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	now := time.Now().UTC()
	st := artifactPauseSetting{
		Paused:    in.Paused,
		Reason:    reason,
		UpdatedAt: now,
		By:        sess.IDHash,
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if h.store != nil {
		if err := h.store.PutSetting(ctx, artifactGlobalPauseSetting, st); err != nil {
			h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
			return
		}
	}
	h.artifacts.paused.Store(in.Paused)
	if s, ok := h.artifactStore(); ok {
		action := "global_resume"
		if in.Paused {
			action = "global_pause"
		}
		_ = s.RecordArtifactAdminAudit(ctx, h.hubID(), "", action, sess.IDHash, reason, now)
	}
	writeJSON(w, adminArtifactsPauseResponse{
		Paused:         in.Paused,
		PauseReason:    reason,
		PauseUpdatedAt: now,
	})
}

func (h *Hub) adminRevokeArtifact(w http.ResponseWriter, r *http.Request) {
	if h.memberRefuses(w) {
		return
	}
	sess, ok := h.adminSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" || len(reason) > 500 {
		writeErrCode(routeLanguageWriter{ResponseWriter: w, language: h.requestLang(r)}, http.StatusBadRequest, "reason_required", i18n.Err("artifacts.admin_reason_required"))
		return
	}
	s, ok := h.artifactStore()
	if !ok {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	artID := r.PathValue("id")
	err := s.AdminRevokeArtifact(ctx, h.hubID(), artID, sess.IDHash, reason, time.Now().UTC())
	if errors.Is(err, db.ErrArtifactNotFound) {
		h.artifactErr(w, r, http.StatusNotFound, "not_found", "artifacts.not_found")
		return
	}
	if err != nil {
		h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
		return
	}
	writeJSON(w, adminArtifactRevokeResponse{
		ArtifactID: artID,
		Status:     "revoked",
		Reason:     reason,
	})
}
