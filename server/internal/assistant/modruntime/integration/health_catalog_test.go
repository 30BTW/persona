package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

type healthCatalogStore struct {
	*platformtest.MemStore
	mu         sync.Mutex
	extensions map[string]extension.Record
	markets    map[string]extension.MarketRecord
	secrets    map[string]map[string]string
	spaceID    string
}

func newHealthCatalogStore(spaceID string) *healthCatalogStore {
	return &healthCatalogStore{
		MemStore:   &platformtest.MemStore{},
		extensions: map[string]extension.Record{},
		markets:    map[string]extension.MarketRecord{},
		secrets:    map[string]map[string]string{},
		spaceID:    spaceID,
	}
}

func (s *healthCatalogStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.Record, 0, len(s.extensions))
	for _, r := range s.extensions {
		out = append(out, r)
	}
	return out, nil
}

func (s *healthCatalogStore) PutExtension(_ context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extensions[r.ID] = r
	return nil
}

func (s *healthCatalogStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.extensions, id)
	delete(s.secrets, id)
	return nil
}

func (s *healthCatalogStore) ExtensionSecrets(_ context.Context, id string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for k, v := range s.secrets[id] {
		out[k] = v
	}
	return out, nil
}

func (s *healthCatalogStore) PutExtensionSecret(_ context.Context, id, name, sealed string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secrets[id] == nil {
		s.secrets[id] = map[string]string{}
	}
	s.secrets[id][name] = sealed
	return nil
}

func (s *healthCatalogStore) DeleteExtensionSecret(_ context.Context, id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.secrets[id], name)
	return nil
}

func (s *healthCatalogStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

func (s *healthCatalogStore) ExtensionMarkets(context.Context) ([]extension.MarketRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.MarketRecord, 0, len(s.markets))
	for _, r := range s.markets {
		out = append(out, r)
	}
	return out, nil
}

func (s *healthCatalogStore) PutExtensionMarket(_ context.Context, r extension.MarketRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markets[r.ID] = r
	return nil
}

func (s *healthCatalogStore) DeleteExtensionMarket(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.markets, id)
	return nil
}

func (s *healthCatalogStore) ExtensionStorageSpaceID(context.Context, string, time.Time) (string, bool, error) {
	if s.spaceID == "" {
		return "", false, nil
	}
	return s.spaceID, true, nil
}

func (s *healthCatalogStore) ExtensionStorage(_ context.Context, _ extension.StorageScope, initial json.RawMessage, update db.StorageUpdate) (any, error) {
	_, result, _, err := update(initial, "")
	return result, err
}

func (s *healthCatalogStore) RetainedExtensionStorage(context.Context, extension.StorageScope) ([]db.ExtensionStorageRetained, error) {
	return nil, nil
}

func (s *healthCatalogStore) RestoreExtensionStorage(context.Context, extension.StorageScope, string, string, string, json.RawMessage, db.StorageUpdate) error {
	return nil
}

type staticClaimedHealthPolicy struct {
	mu        sync.Mutex
	contract  modapi.ClaimedModuleContract
	ownership modapi.ModuleOwnership
}

func (p *staticClaimedHealthPolicy) Contract() modapi.ClaimedModuleContract { return p.contract }

func (p *staticClaimedHealthPolicy) ModuleOwnershipSnapshot(context.Context) (modapi.ModuleOwnership, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ownership, nil
}

func (p *staticClaimedHealthPolicy) RefreshClaimEvidence(context.Context, modapi.ModuleOwnership, modapi.PackageEvidence, string) error {
	return nil
}

func (p *staticClaimedHealthPolicy) setState(state string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ownership.State = state
}

func healthCompiledInBuild() bool {
	for _, m := range kernel.Builtin() {
		if m.Info().ID == healthhost.ModuleID {
			return true
		}
	}
	return false
}

// TestHealthCapabilitiesCatalogReflectsClaimedExtension verifies issue #49973 end-to-end across
// extmgr.CapabilityExtensions, healthhost.ClaimedModule, modules/all/healthMetadata, and
// GET /api/v1/assistant/capabilities.
func TestHealthCapabilitiesCatalogReflectsClaimedExtension(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher fixture")
	}
	const (
		managerID = "health-catalog-mgr"
		spaceID   = "space-health-1"
		pkgDigest = "sha256:health-claimed-test"
	)
	marketSpec := extension.Official.Spec
	keyText := extension.Official.SigningKey
	localServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(localServer.Close)
	rawManifest, err := os.ReadFile("../../../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	full, err := extension.Parse(rawManifest)
	if err != nil {
		t.Fatal(err)
	}
	platformKey := runtime.GOOS + "-" + runtime.GOARCH
	cmdRel, ok := full.Runtime.Command.For(platformKey)
	if !ok || cmdRel == "" {
		t.Fatalf("manifest has no runtime command for %s", platformKey)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installedAt := time.UnixMicro(1766476800123456).UTC()
	compiled := healthCompiledInBuild()

	startEnv := func(t *testing.T, install, recordEnabled, spawnHealthy bool, authorityState string, switchEnabled bool) (*assistant.Service, *extmgr.Manager, *staticClaimedHealthPolicy) {
		t.Helper()
		dir, err := os.MkdirTemp("", "hc-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		st := newHealthCatalogStore(spaceID)
		saved := assistant.ModuleSwitch{}
		if switchEnabled {
			saved.Enabled = []string{healthhost.ModuleID}
		}
		if err := st.PutSetting(t.Context(), "modules", saved); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.PutSetting(t.Context(), "extension_official_market", struct {
			Spec string `json:"spec"`
		}{Spec: marketSpec}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutExtensionMarket(t.Context(), extension.MarketRecord{
			ID: "official", Spec: marketSpec, SigningKey: keyText,
			Index: json.RawMessage(`{}`), FetchedAt: &now, AddedAt: now,
			Signature: extension.MarketSignature{State: extension.SigSigned},
		}); err != nil {
			t.Fatal(err)
		}
		if install {
			pkgDir := filepath.Join(dir, "extensions", "installed", healthhost.ProviderID, full.Version)
			binPath := filepath.Join(pkgDir, filepath.FromSlash(cmdRel))
			if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkgDir, extension.ManifestFile), rawManifest, 0o644); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_HEALTH_PLUGIN=1 PERSONA_TEST_HEALTH_VERSION=%q exec %q \"$@\"\n", full.Version, self)
			if !spawnHealthy {
				script = "#!/bin/sh\nexit 1\n"
			}
			if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := st.PutExtension(t.Context(), extension.Record{
				ID: healthhost.ProviderID, Source: extension.SourceInstalled, Version: full.Version,
				Manifest: rawManifest, Enabled: recordEnabled, InstalledAt: installedAt, UpdatedAt: installedAt,
				Granted: full.Permissions, GrantedDigest: extension.Digest(full),
				Origin: extension.MarketOrigin("official", healthhost.ProviderID), MarketKey: keyText, PackageDigest: pkgDigest,
			}); err != nil {
				t.Fatal(err)
			}
		}

		contract := healthhost.ClaimedModule(nil).Contract()
		policy := &staticClaimedHealthPolicy{
			contract: contract,
			ownership: modapi.ModuleOwnership{
				State: authorityState, Epoch: 3,
				Target: modapi.ClaimedInstallationTarget{
					Extension: contract.ID, StorageKey: healthhost.ProviderID, SpaceID: spaceID,
					InstallationGeneration: installedAt.UnixMicro(),
				},
				Evidence: modapi.PackageEvidence{PackageVersion: full.Version, PackageDigest: pkgDigest},
			},
		}
		off := assistant.ReadModuleSwitch(t.Context(), st, t.Logf)
		extHost := extmgr.New(extmgr.Options{
			ManagerID: managerID, HubURL: localServer.URL, Store: st, Dir: dir,
			Modules:       moduleswitch.Off(off...),
			ClaimedModule: policy,
		})
		svc := assistant.New(assistant.Options{
			ID: managerID, Store: func() assistant.Store { return st }, ModulesOff: off,
		})
		svc.SetExtensions(extHost)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- extHost.Run(ctx) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		select {
		case <-extHost.Started():
		case <-time.After(15 * time.Second):
			t.Fatal("extension manager did not start")
		}
		return svc, extHost, policy
	}

	readCatalog := func(t *testing.T, svc *assistant.Service) []assistantwire.CapabilityCatalogItem {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, assistantwire.CapabilitiesCatalogPath, nil)
		req.Header.Set(assistantwire.ManagerHeader, managerID)
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET capabilities = %d %s", w.Code, w.Body)
		}
		var catalog assistantwire.CapabilityCatalog
		if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
			t.Fatal(err)
		}
		var healthItems []assistantwire.CapabilityCatalogItem
		for _, item := range catalog.Items {
			if item.Ref.ID == healthhost.ModuleID || item.ModuleLifecycle != nil && item.ModuleLifecycle.ModuleID == healthhost.ModuleID {
				healthItems = append(healthItems, item)
			}
		}
		return healthItems
	}

	waitCatalog := func(t *testing.T, svc *assistant.Service, timeout time.Duration, pred func([]assistantwire.CapabilityCatalogItem) bool, desc string) []assistantwire.CapabilityCatalogItem {
		t.Helper()
		deadline := time.NewTimer(timeout)
		defer deadline.Stop()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			items := readCatalog(t, svc)
			if pred(items) {
				return items
			}
			select {
			case <-tick.C:
			case <-deadline.C:
				t.Fatalf("%s: %+v", desc, items)
			}
		}
	}

	t.Run("claimed running health extension produces one ready card and hot-switches cleanly", func(t *testing.T) {
		svc, _, _ := startEnv(t, true, true, true, modapi.ModuleOwnershipClaimed, true)

		// Wait until the spawned health extension process completes startup and becomes ready.
		items := waitCatalog(t, svc, 10*time.Second, func(items []assistantwire.CapabilityCatalogItem) bool {
			return len(items) == 1 && items[0].Availability.State == assistantwire.CapabilityStateAvailable &&
				items[0].Effective != nil && items[0].Effective.Usable
		}, "claimed running health never became available")
		item := items[0]
		if item.Ref.Kind != assistantwire.CapabilityKindExtension || item.Ref.ID != healthhost.ProviderID {
			t.Fatalf("ref = %+v, want extension/health", item.Ref)
		}
		lc := item.ModuleLifecycle
		if lc == nil || lc.ModuleID != healthhost.ModuleID || !lc.Enabled || !lc.Loaded || lc.Compiled != compiled || lc.RestartRequired {
			t.Fatalf("lifecycle = %+v (compiled=%v)", lc, compiled)
		}
		if compiled && !lc.HotReload {
			t.Fatalf("compiled health module must be hot-reloadable: %+v", lc)
		}

		// Switching Health module off hot-reloads to module_off/disabled without duplicating cards.
		put := func(state string) {
			t.Helper()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ModulesPath,
				strings.NewReader(`{"module":"health","state":"`+state+`"}`))
			req.Header.Set(assistantwire.ManagerHeader, managerID)
			w := httptest.NewRecorder()
			svc.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("PUT modules %s = %d %s", state, w.Code, w.Body)
			}
		}
		put("disabled")
		items = readCatalog(t, svc)
		if len(items) != 1 || items[0].Availability.State != assistantwire.CapabilityStateModuleOff ||
			items[0].Effective == nil || items[0].Effective.Usable || items[0].Effective.State != assistantwire.CapabilityEffectiveStatusDisabled ||
			items[0].ModuleLifecycle == nil || items[0].ModuleLifecycle.Enabled || items[0].ModuleLifecycle.Loaded {
			t.Fatalf("after disabling health switch: %+v", items)
		}

		put("enabled")
		items = readCatalog(t, svc)
		if len(items) != 1 || items[0].Availability.State != assistantwire.CapabilityStateAvailable ||
			items[0].Effective == nil || !items[0].Effective.Usable ||
			items[0].ModuleLifecycle == nil || !items[0].ModuleLifecycle.Enabled || !items[0].ModuleLifecycle.Loaded {
			t.Fatalf("after re-enabling health switch: %+v", items)
		}
	})

	t.Run("claimed disabled extension reports disabled and unloaded", func(t *testing.T) {
		svc, _, _ := startEnv(t, true, false, true, modapi.ModuleOwnershipClaimed, true)
		items := readCatalog(t, svc)
		if len(items) != 1 {
			t.Fatalf("items = %+v, want 1", items)
		}
		item := items[0]
		if item.Ref.Kind != assistantwire.CapabilityKindExtension || item.Availability.State != assistantwire.CapabilityStateDisabled ||
			item.ModuleLifecycle == nil || item.ModuleLifecycle.Loaded ||
			item.Effective == nil || item.Effective.Usable || item.Effective.State != assistantwire.CapabilityEffectiveStatusDisabled {
			t.Fatalf("claimed disabled health item = %+v", item)
		}
	})

	t.Run("claimed extension not running reports unavailable", func(t *testing.T) {
		svc, _, _ := startEnv(t, true, true, false, modapi.ModuleOwnershipClaimed, true)
		waitCatalog(t, svc, 5*time.Second, func(items []assistantwire.CapabilityCatalogItem) bool {
			return len(items) == 1 && items[0].Availability.State == assistantwire.CapabilityStateUnavailable &&
				items[0].ModuleLifecycle != nil && !items[0].ModuleLifecycle.Loaded &&
				items[0].Effective != nil && !items[0].Effective.Usable && items[0].Effective.State == assistantwire.CapabilityEffectiveStatusUnavailable
		}, "non-running claimed health did not settle to unavailable")
	})

	t.Run("unclaimed official extension is not adopted before takeover", func(t *testing.T) {
		svc, _, policy := startEnv(t, true, true, true, modapi.ModuleOwnershipLegacy, true)
		// Wait until the running extension itself is available before checking unclaimed isolation.
		items := waitCatalog(t, svc, 10*time.Second, func(items []assistantwire.CapabilityCatalogItem) bool {
			for _, item := range items {
				if item.Ref.Kind == assistantwire.CapabilityKindExtension && item.Availability.State == assistantwire.CapabilityStateAvailable {
					return true
				}
			}
			return false
		}, "unclaimed running health extension did not reach available")
		for _, item := range items {
			if item.Ref.Kind == assistantwire.CapabilityKindExtension && item.ModuleLifecycle != nil {
				t.Fatalf("unclaimed extension must not own module lifecycle: %+v", item)
			}
			if item.Ref.Kind == assistantwire.CapabilityKindBuiltinModule &&
				(item.Availability.State != assistantwire.CapabilityStateUnavailable || item.Availability.Reason != assistantwire.CapabilityAvailabilityReasonManagedElsewhere) {
				t.Fatalf("unclaimed built-in module card = %+v, want unavailable/managed_elsewhere", item)
			}
		}

		// Completing takeover fuses the running extension into one ready Health card without restart.
		policy.setState(modapi.ModuleOwnershipClaimed)
		after := readCatalog(t, svc)
		if len(after) != 1 || after[0].Ref.Kind != assistantwire.CapabilityKindExtension ||
			after[0].Availability.State != assistantwire.CapabilityStateAvailable ||
			after[0].ModuleLifecycle == nil || !after[0].ModuleLifecycle.Loaded ||
			after[0].Effective == nil || !after[0].Effective.Usable {
			t.Fatalf("after takeover: %+v", after)
		}
	})

	t.Run("not installed reflects module_off when off and unavailable when on", func(t *testing.T) {
		if !compiled {
			t.Skip("built-in health metadata is excluded in this build")
		}
		offSvc, _, _ := startEnv(t, false, false, false, modapi.ModuleOwnershipLegacy, false)
		offItems := readCatalog(t, offSvc)
		if len(offItems) != 1 || offItems[0].Availability.State != assistantwire.CapabilityStateModuleOff ||
			offItems[0].Effective == nil || offItems[0].Effective.Usable {
			t.Fatalf("uninstalled + off = %+v", offItems)
		}
		onSvc, _, _ := startEnv(t, false, false, false, modapi.ModuleOwnershipLegacy, true)
		onItems := readCatalog(t, onSvc)
		if len(onItems) != 1 || onItems[0].Availability.State != assistantwire.CapabilityStateUnavailable ||
			onItems[0].Effective == nil || onItems[0].Effective.Usable {
			t.Fatalf("uninstalled + on = %+v", onItems)
		}
	})
}
