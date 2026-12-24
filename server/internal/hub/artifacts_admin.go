package hub

import (
	"context"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	artifactapp "github.com/nwverse/persona/server/internal/hub/artifacts/app"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Hub) artifactAdminRoutesDeps() artifactapp.AdminDeps {
	return artifactapp.AdminDeps{
		MemberRefuses: h.memberRefuses,
		AdminSession:  h.adminSession,
		Err:           h.artifactErr,
		ReasonRequired: func(w http.ResponseWriter, r *http.Request) {
			writeErrCode(routeLanguageWriter{ResponseWriter: w, language: h.requestLang(r)}, http.StatusBadRequest, "reason_required", i18n.Err("artifacts.admin_reason_required"))
		},
		DeleteReasonRequired: func(w http.ResponseWriter, r *http.Request) {
			h.artifactErr(w, r, http.StatusBadRequest, "reason_required", "artifacts.admin_delete_reason_required")
		},
		ArtifactStore: h.artifactStore,
		HubID:         h.hubID,
		LoadPause: func(ctx context.Context, dst *artifactapp.PauseSetting) error {
			if h.store == nil {
				return nil
			}
			_, err := h.store.Setting(ctx, artifactGlobalPauseSetting, dst)
			return err
		},
		StorePause: func(ctx context.Context, value artifactapp.PauseSetting) error {
			if h.store == nil {
				return nil
			}
			return h.store.PutSetting(ctx, artifactGlobalPauseSetting, value)
		},
		Paused:    func() bool { return h.artifacts.paused.Load() },
		SetPaused: func(paused bool) { h.artifacts.paused.Store(paused) },
		OwnerLabels: func(ctx context.Context) map[string]string {
			labels := map[string]string{}
			if auth := h.ownerAuthStore(); auth != nil && h.hubID() != "" {
				if subs, err := auth.OwnerSubjects(ctx, h.hubID()); err == nil {
					for _, sub := range subs {
						labels[sub.Subject] = sub.Label
					}
				}
			}
			return labels
		},
		Origin: h.artifactsOrigin,
		Config: func() (mode, defaultNetwork string) {
			if h.cfg != nil && h.cfg.Artifacts != nil {
				return h.cfg.Artifacts.effectiveMode(), h.cfg.Artifacts.effectiveDefaultNetwork()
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
func (h *Hub) adminListArtifacts(w http.ResponseWriter, r *http.Request) {
	artifactapp.AdminListArtifacts(w, r, h.artifactAdminRoutesDeps())
}

func (h *Hub) adminPermanentDeleteArtifact(w http.ResponseWriter, r *http.Request) {
	artifactapp.AdminPermanentDeleteArtifact(w, r, h.artifactAdminRoutesDeps())
}

func (h *Hub) notifyArtifactDeletedByAdmin(ctx context.Context, s *db.DB, ownerSubject, artifactID, title, reason string) int {
	if s == nil || ownerSubject == "" {
		return 0
	}
	creds, err := s.ArtifactOwnerActiveCredentials(ctx, h.hubID(), ownerSubject)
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
	if h.push != nil {
		policy := pushPolicy{
			kind:   kindAlert,
			level:  assistantwire.LevelP0,
			system: true,
		}
		h.push.sendFromPolicy("", policy, build, "artifact_delete:"+artifactID, nil, quietNone, func(d Device) bool {
			return d.CredentialID != "" && allowed[d.CredentialID]
		}, nil)
	}
	h.notifyWSForCredentials("artifact_deleted_by_admin", build, allowed)
	return len(allowed)
}
