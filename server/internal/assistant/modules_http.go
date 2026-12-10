package assistant

import (
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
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
	writeModuleSwitchView(w, sw, s.moduleRuntime.For(r.Context()))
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
	writeModuleSwitchView(w, sw, s.moduleRuntime.Current())
}

func writeModuleSwitchView(w http.ResponseWriter, sw ModuleSwitch, snapshot *modruntime.Snapshot) {
	modules := snapshot.Kernel()
	loaded := []string{}
	for _, mod := range modules.Modules() {
		loaded = append(loaded, mod.ID)
	}
	slices.Sort(loaded)
	apierr.WriteJSON(w, assistantwire.ModuleSwitchView{
		Enabled: append([]string{}, sw.Enabled...), Disabled: sw.Disabled, OptIn: settings.ModuleOptIns(modules.OptIn()), Loaded: loaded,
		RestartRequired: snapshot.RestartRequired(sw),
	})
}
