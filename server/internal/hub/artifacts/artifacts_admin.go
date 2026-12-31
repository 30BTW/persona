package artifacts

import (
	"context"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	artifactapp "github.com/nwverse/persona/server/internal/hub/artifacts/app"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Service) artifactAdminRoutesDeps() artifactapp.AdminDeps {
	return artifactapp.AdminDeps{
		MemberRefuses: h.MemberRefuses,
		AdminSession:  h.AdminSession,
		Err:           h.artifactErr,
		ReasonRequired: func(w http.ResponseWriter, r *http.Request) {
			writeErrCode(w, r, h.RequestLang(r), http.StatusBadRequest, "reason_required", i18n.Err("artifacts.admin_reason_required"))
		},
		DeleteReasonRequired: func(w http.ResponseWriter, r *http.Request) {
			h.artifactErr(w, r, http.StatusBadRequest, "reason_required", "artifacts.admin_delete_reason_required")
		},
		ArtifactStore: h.artifactStore,
		HubID:         h.HubID,
		LoadPause: func(ctx context.Context, dst *artifactapp.PauseSetting) error {
			if h.SettingsStore() == nil {
				return nil
			}
			_, err := h.SettingsStore().Setting(ctx, artifactGlobalPauseSetting, dst)
			return err
		},
		StorePause: func(ctx context.Context, value artifactapp.PauseSetting) error {
			if h.SettingsStore() == nil {
				return nil
			}
			return h.SettingsStore().PutSetting(ctx, artifactGlobalPauseSetting, value)
		},
		Paused:      func() bool { return h.artifacts.paused.Load() },
		SetPaused:   func(paused bool) { h.artifacts.paused.Store(paused) },
		OwnerLabels: h.OwnerLabels,
		Origin:      h.artifactsOrigin,
		Config: func() (mode, defaultNetwork string) {
			if cfg := h.ConfigView().Artifacts(); cfg != nil {
				return cfg.effectiveMode(), cfg.effectiveDefaultNetwork()
			}
			return artifactModePath, artifactNetStandard
		},
		Limits:           h.artifactLimits,
		WriteMutationErr: h.writeArtifactMutationErr,
		ClearViews:       func(artifactID string) { h.artifacts.views.Clear(artifactID) },
		DraftSettled:     h.notifyArtifactDraftSettled,
		NotifyDeleted:    h.notifyArtifactDeletedByAdmin,
	}
}

// adminListArtifacts and adminPermanentDeleteArtifact keep their root methods for the white-box tests that call
// the handlers directly; the admin mux mounts the same handlers through artifactapp.RegisterAdminRoutes.
func (h *Service) adminListArtifacts(w http.ResponseWriter, r *http.Request) {
	artifactapp.AdminListArtifacts(w, r, h.artifactAdminRoutesDeps())
}

func (h *Service) adminPermanentDeleteArtifact(w http.ResponseWriter, r *http.Request) {
	artifactapp.AdminPermanentDeleteArtifact(w, r, h.artifactAdminRoutesDeps())
}

func (h *Service) notifyArtifactDeletedByAdmin(ctx context.Context, s *db.DB, ownerSubject, artifactID, title, reason string) int {
	if s == nil || ownerSubject == "" {
		return 0
	}
	creds, err := s.ArtifactOwnerActiveCredentials(ctx, h.HubID(), ownerSubject)
	if err != nil || len(creds) == 0 {
		return 0
	}
	allowed := make(map[string]bool, len(creds))
	for _, cid := range creds {
		if cid != "" {
			allowed[cid] = true
		}
	}
	if len(allowed) == 0 {
		return 0
	}
	build := func(l i18n.Lang) map[string]any {
		alertTitle := i18n.T(l, "artifacts.admin_deleted_title")
		var body string
		if strings.TrimSpace(title) != "" {
			body = i18n.T(l, "artifacts.admin_deleted_body", i18n.Args{
				"title":  i18n.Verbatim(title),
				"reason": i18n.Verbatim(reason),
			})
		} else {
			body = i18n.T(l, "artifacts.admin_deleted_body_untitled", i18n.Args{
				"reason": i18n.Verbatim(reason),
			})
		}
		return map[string]any{
			"aps": map[string]any{
				"alert": map[string]any{"title": alertTitle, "body": body},
				"sound": "default",
			},
			"kind":        "artifact_deleted_by_admin",
			"artifact_id": artifactID,
		}
	}
	h.PushCredentialAlert("artifact_deleted_by_admin", assistantwire.LevelP0, true, "artifact_delete:"+artifactID, build, allowed)
	h.NotifyCredentials("artifact_deleted_by_admin", build, allowed)
	return len(allowed)
}
