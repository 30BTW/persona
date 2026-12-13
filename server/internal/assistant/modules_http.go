package assistant

import (
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) moduleSwitchRoutes() {
	s.handle(assistantwire.RouteGetModules, s.moduleSwitchHTTP)
	s.handle(assistantwire.RoutePutModules, s.moduleSwitchHTTP)
}

func (s *Service) moduleSwitchHTTP(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-profile.module_switch_owner"))
		return
	}
	write := r.Method == http.MethodPut
	if !s.settingsTarget(w, r, write) {
		return
	}
	ctx := r.Context()
	snapshot := s.moduleRuntime.For(ctx)
	var sw settings.ModuleSwitch
	var err error
	if write {
		var in assistantwire.ModuleSwitchUpdate
		if !apierr.ReadAdminJSON(w, r, &in) {
			return
		}
		if in.Module == "" || !in.State.Valid() {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.module_switch_request"))
			return
		}
		modules := snapshot.Kernel()
		optIn := settings.ModuleOptIns(modules.OptIn())
		if err := settings.ValidateModuleSwitchID(modules, in.Module, optIn); err != nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.module_switch_unknown", i18n.Args{"id": in.Module}))
			return
		}
		sw, err = s.moduleChanges.PatchAs(ctx, s.store(), in, slices.Contains(optIn, in.Module), r.Header.Get(assistantwire.DeviceIDHeader))
		snapshot = s.moduleRuntime.Current()
	} else {
		sw, err = settings.ReadModuleSwitch(ctx, s.store())
	}
	if errors.Is(err, settings.ErrModuleSwitchUnavailable) {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-profile.module_switch_unavailable"))
		return
	}
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	view := snapshot.SwitchView(sw)
	if err := s.moduleChanges.ProjectAliases(ctx, &view); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-profile.module_switch_unavailable"))
		return
	}
	apierr.WriteJSON(w, view)
}
