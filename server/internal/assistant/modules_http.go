package assistant

import (
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) moduleSwitchRoutes() {
	s.handle(assistantwire.RouteGetModules, s.getModulesHTTP)
	s.handle(assistantwire.RoutePutModules, s.putModuleHTTP)
}

func (s *Service) getModulesHTTP(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-profile.module_switch_owner"))
		return
	}
	if !s.settingsTarget(w, r, false) {
		return
	}
	sw, err := settings.ReadModuleSwitch(r.Context(), s.store())
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	s.writeModuleView(w, r, s.moduleRuntime.For(r.Context()).SwitchView(sw))
}

func (s *Service) writeModuleView(w http.ResponseWriter, r *http.Request, view assistantwire.ModuleSwitchView) {
	s.weeklyReviews().Project(r.Context(), &view, nil)
	apierr.WriteJSON(w, view)
}

func (s *Service) putModuleHTTP(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-profile.module_switch_owner"))
		return
	}
	if !s.explicitSettingsTarget(w, r) {
		return
	}
	var in assistantwire.ModuleSwitchUpdate
	if !apierr.ReadAdminJSON(w, r, &in) {
		return
	}
	if in.Module == "" || !in.State.Valid() {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.module_switch_request"))
		return
	}
	if in.Module == reviews.WeeklyID {
		if err := s.weeklyReviews().Switch(r.Context(), in, r.Header.Get(assistantwire.DeviceIDHeader)); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-profile.module_switch_unavailable"))
			return
		}
		s.getModulesHTTP(w, r)
		return
	}
	modules := s.moduleKernel(r.Context())
	optIn := settings.ModuleOptIns(modules.OptIn())
	if err := settings.ValidateModuleSwitchID(modules, in.Module, optIn); err != nil {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.module_switch_unknown", i18n.Args{"id": in.Module}))
		return
	}
	sw, err := s.moduleChanges.Patch(r.Context(), s.store(), in, slices.Contains(optIn, in.Module))
	if errors.Is(err, settings.ErrModuleSwitchUnavailable) {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-profile.module_switch_unavailable"))
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	s.writeModuleView(w, r, s.moduleRuntime.Current().SwitchView(sw))
}
