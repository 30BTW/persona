package models

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/i18n"
)

var errRoleNotFound = i18n.Err("assistant-model_profiles.err_role_not_found")

type modelRoleInput struct {
	ModelTier
	Revision   *int64 `json:"revision"`
	PreviousID string `json:"previous_id,omitempty"`
	Inherit    bool   `json:"inherit,omitempty"`
	Default    *bool  `json:"default,omitempty"`
}

func (c *Component) modelRoleRoutes() {
	allowed := func(w http.ResponseWriter, r *http.Request) bool {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_profiles.err_role"))
			return false
		}
		if !c.collaborationRolesEnabled(r.Context()) {
			apierr.Write(w, http.StatusConflict, i18n.Err("assistant-model_profiles.err_roles_disabled"))
			return false
		}
		return true
	}
	writeCatalog := func(w http.ResponseWriter, r *http.Request) {
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		roles, err := c.modelRolesView(ctx)
		if err != nil {
			apierr.Write(w, modelProfileStatus(err), err)
			return
		}
		apierr.WriteJSON(w, roles)
	}
	edit := func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		remove := r.Method == http.MethodDelete
		var input modelRoleInput
		if remove {
			revision, err := modelProfileDeleteRevision(r)
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			input.Revision = revision
		} else if err := decodeSingleJSONObject(w, r, &input, 64<<10, false, CheckForbiddenProfilePayload); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if input.Revision == nil || *input.Revision < 0 {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models.err_revision_required"))
			return
		}
		ctx := r.Context()
		id := strings.TrimSpace(r.PathValue("id"))
		c.models.Mu.Lock()
		catalog, err := c.loadRoleCatalog(ctx)
		if err == nil {
			if catalog.revision() != *input.Revision {
				err = ErrModelProfileConflict
			} else {
				err = c.editRole(ctx, &catalog, id, input, remove, RequestActor(r))
			}
		}
		c.models.Mu.Unlock()
		if err != nil {
			status := modelProfileStatus(err)
			if errors.Is(err, errRoleNotFound) {
				status = http.StatusNotFound
			}
			apierr.Write(w, status, err)
			return
		}
		c.host.ProfileChanged(ctx)
		c.ProfileEvent(ctx, catalog.state.Active)
		writeCatalog(w, r)
	}
	c.host.Handle("GET /api/v1/model-roles", func(w http.ResponseWriter, r *http.Request) {
		if allowed(w, r) {
			writeCatalog(w, r)
		}
	})
	c.host.Handle("PUT /api/v1/model-roles/{id}", edit)
	c.host.Handle("DELETE /api/v1/model-roles/{id}", edit)
}
