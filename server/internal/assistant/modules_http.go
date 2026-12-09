package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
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
	sw, err := s.storedModuleSwitch(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	s.writeModuleSwitchView(w, sw, s.optInModules())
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
	optIn := s.optInModules()
	if err := s.validateSwitchModule(in.Module, optIn); err != nil {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-profile.module_switch_unknown", i18n.Args{"id": in.Module}))
		return
	}
	st, ok := s.store().(interface {
		UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
	})
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-profile.module_switch_unavailable"))
		return
	}
	var sw ModuleSwitch
	_, err := st.UpdateSetting(r.Context(), modulesKey, func(raw json.RawMessage) (json.RawMessage, error) {
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &sw); err != nil {
				return nil, err
			}
		}
		before := canonicalModuleSwitch(sw)
		matches := func(id string) bool { return id == in.Module }
		sw.Enabled = slices.DeleteFunc(sw.Enabled, matches)
		sw.Disabled = slices.DeleteFunc(sw.Disabled, matches)
		switch in.State {
		case assistantwire.ModuleSwitchStateDisabled:
			sw.Disabled = append(sw.Disabled, in.Module)
		case assistantwire.ModuleSwitchStateEnabled:
			if slices.Contains(optIn, in.Module) {
				sw.Enabled = append(sw.Enabled, in.Module)
			}
		}
		sw = canonicalModuleSwitch(sw)
		if before.equal(sw) {
			return nil, nil
		}
		return json.Marshal(sw)
	})
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	s.writeModuleSwitchView(w, sw, optIn)
}

func (s *Service) writeModuleSwitchView(w http.ResponseWriter, sw ModuleSwitch, optIn []string) {
	loaded := []string{}
	for _, mod := range s.modules.Modules() {
		loaded = append(loaded, mod.ID)
	}
	slices.Sort(loaded)
	apierr.WriteJSON(w, assistantwire.ModuleSwitchView{
		Enabled: append([]string{}, sw.Enabled...), Disabled: sw.Disabled, OptIn: optIn, Loaded: loaded,
		RestartRequired: !s.modules.MatchesSwitch(sw.off(optIn)),
	})
}
