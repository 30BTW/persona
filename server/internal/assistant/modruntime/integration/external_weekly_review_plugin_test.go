package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/integrationcatalog"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestExternalAndWeeklyReviewPluginsDefaultOffSingleDualAndPersistence(t *testing.T) {
	requireBuiltinModules(t, "external-review", "weekly-review")
	if !slices.Contains(settings.ModuleOptIns(nil), "external-review") {
		t.Fatalf("ModuleOptIns = %v, want external-review", settings.ModuleOptIns(nil))
	}
	if !slices.Contains(settings.ModuleOptIns(nil), "weekly-review") {
		t.Fatalf("ModuleOptIns = %v, want weekly-review", settings.ModuleOptIns(nil))
	}

	request := func(svc *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}

	boot := func(st *pluginLifecycleStore) *assistant.Service {
		off := assistant.ReadModuleSwitch(t.Context(), st, t.Logf)
		return assistant.New(assistant.Options{
			ID: "assistant", Hub: &pluginTestHub{}, Store: func() assistant.Store { return st }, Logf: t.Logf, ModulesOff: off,
		})
	}

	// 1. Fresh install: both external-review and weekly-review are opt-in and off by default.
	st := newPluginLifecycleStore()
	svc := boot(st)
	rec := request(svc, http.MethodGet, assistantwire.ModulesPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET modules = %d %s", rec.Code, rec.Body.String())
	}
	var view assistantwire.ModuleSwitchView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("unmarshal modules view: %v", err)
	}
	if !slices.Contains(view.OptIn, "external-review") || !slices.Contains(view.OptIn, "weekly-review") {
		t.Fatalf("OptIn missing external-review/weekly-review: %v", view.OptIn)
	}
	if slices.Contains(view.Loaded, "external-review") || slices.Contains(view.Enabled, "external-review") {
		t.Fatalf("fresh install should keep external-review off: %+v", view)
	}
	if slices.Contains(view.Enabled, "weekly-review") {
		t.Fatalf("fresh install should keep weekly-review off: %+v", view)
	}

	// 2. Upgrade with unrelated module choices still keeps both opt-in modules disabled.
	_ = st.PutSetting(t.Context(), db.ModulesSettingKey, db.ModuleSwitch{Disabled: []string{"glasses"}})
	offUpgrade := assistant.ReadModuleSwitch(t.Context(), st, t.Logf)
	if !slices.Contains(offUpgrade, "external-review") {
		t.Fatalf("upgrade without explicit selection should keep external-review off: %v", offUpgrade)
	}

	// 3. Single-enable external-review -> saved with restart_required, active after restart, weekly-review stays off.
	rec = request(svc, http.MethodPut, assistantwire.ModulesPath, `{"module":"external-review","state":"enabled"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable external-review = %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode enable view: %v", err)
	}
	if !slices.Contains(view.Enabled, "external-review") || !view.RestartRequired || slices.Contains(view.Loaded, "external-review") {
		t.Fatalf("cold enable external-review view: %+v", view)
	}

	svcAfterRestart := boot(st)
	rec = request(svcAfterRestart, http.MethodGet, assistantwire.ModulesPath, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode restarted view: %v", err)
	}
	if !slices.Contains(view.Loaded, "external-review") || !slices.Contains(view.Enabled, "external-review") || view.RestartRequired {
		t.Fatalf("restarted external-review view: %+v", view)
	}

	// 4. Verify integrationcatalog projects external-review as a featured builtin module in "apps".
	cat := integrationcatalog.NewCapabilities(
		assistantwire.IntegrationManagerID("assistant"),
		integrationcatalog.NewInput(
			integrationcatalog.Read[assistantwire.IntegrationExtensionRead](nil, nil),
			integrationcatalog.Read[channel.View](nil, nil),
			integrationcatalog.Read[assistantwire.IntegrationConnectorRead](nil, nil),
			integrationcatalog.Read[assistantwire.IntegrationSubscriptionRead](nil, nil),
			nil,
		),
		[]integrationcatalog.ModuleState{
			integrationcatalog.NewModuleState(modapi.Info{
				ID: "external-review", API: modapi.API, Origin: modapi.OriginBuiltin, Default: modapi.DefaultOff,
				Title: "External reviews", Categories: []string{"apps"}, Tier: modapi.TierFeatured, Feature: "module.external-review",
			}, true, true, false, false),
		},
		nil,
		i18n.En,
	)
	if !slices.ContainsFunc(cat.Catalog().Items, func(it assistantwire.CapabilityCatalogItem) bool {
		return it.Ref.Kind == assistantwire.CapabilityKindBuiltinModule &&
			it.Ref.ID == "external-review" &&
			it.ModuleLifecycle != nil &&
			it.ModuleLifecycle.Enabled &&
			it.ModuleLifecycle.Loaded &&
			!it.ModuleLifecycle.HotReload
	}) {
		t.Fatalf("capabilities catalog missing external-review builtin module: %+v", cat.Catalog().Items)
	}

	// 5. Disable external-review -> persisted across restart and unloaded on next boot.
	rec = request(svcAfterRestart, http.MethodPut, assistantwire.ModulesPath, `{"module":"external-review","state":"disabled"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable external-review = %d %s", rec.Code, rec.Body.String())
	}
	svcDisabled := boot(st)
	rec = request(svcDisabled, http.MethodGet, assistantwire.ModulesPath, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode disabled view: %v", err)
	}
	if slices.Contains(view.Loaded, "external-review") || slices.Contains(view.Enabled, "external-review") {
		t.Fatalf("re-disabled external-review should not load: %+v", view)
	}
}
