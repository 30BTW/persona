package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

const testClaimedID = "claimed-provider"

func claimedTestExtension(t *testing.T) *extension.Extension {
	t.Helper()
	raw, err := os.ReadFile("../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	full, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	installed := time.UnixMicro(1766476800123456).UTC()
	record := extension.Record{
		ID: testClaimedID, Source: extension.SourceInstalled, Version: full.Version,
		Enabled: true, InstalledAt: installed, UpdatedAt: installed,
		Granted: full.Permissions, GrantedDigest: extension.Digest(full),
	}
	return &extension.Extension{Record: record, Full: full, Manifest: full}
}

func claimedTestContract(p *extension.Extension) modapi.ClaimedModuleContract {
	records := slices.Clone(p.Record.Granted.Storage.Records)
	var contributions []string
	for point := range p.Full.Contributes {
		if ids := p.Full.Items(point); len(ids) > 0 {
			contributions = append(contributions, point+"/"+ids[0])
			break
		}
	}
	return modapi.ClaimedModuleContract{ID: testClaimedID, RequiredRecords: records, RequiredContributions: contributions,
		AllowUnclaimedDevelopment: true}
}

func claimedTestTarget(p *extension.Extension, contract modapi.ClaimedModuleContract) modapi.ClaimedInstallationTarget {
	return modapi.ClaimedInstallationTarget{
		Extension: contract.ID, StorageKey: p.Record.StorageKey(), SpaceID: "space-stable-1",
		InstallationGeneration: p.Record.InstalledAt.UnixMicro(),
	}
}

func TestClaimedInstallationMatchesExactTarget(t *testing.T) {
	p := claimedTestExtension(t)
	contract := claimedTestContract(p)
	target := claimedTestTarget(p, contract)
	matched, enabled := claimedInstallationMatches(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
	if !matched || !enabled {
		t.Fatalf("valid claimed installation rejected: matched=%v enabled=%v", matched, enabled)
	}
}

func TestClaimedInstallationRejectsWrongSourceSpaceGenerationGrantsAndContributions(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *extension.Extension, *modapi.ClaimedInstallationTarget, modapi.ClaimedModuleContract)
	}{
		{name: "hub.json source", mutate: func(_ *testing.T, p *extension.Extension, _ *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			p.Record.Source = extension.SourceHubJSON
		}},
		{name: "attached remote runtime", mutate: func(_ *testing.T, p *extension.Extension, _ *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			p.Record.Remote = &extension.Remote{Package: true, RPCSocket: "attach.sock"}
		}},
		{name: "different package id", mutate: func(_ *testing.T, p *extension.Extension, _ *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			p.Record.ID = "other-provider"
		}},
		{name: "load problem", mutate: func(_ *testing.T, p *extension.Extension, _ *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			p.Problem = "missing program"
		}},
		{name: "wrong storage key", mutate: func(_ *testing.T, _ *extension.Extension, target *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			target.StorageKey = "another-storage-space"
		}},
		{name: "wrong stable space", mutate: func(_ *testing.T, _ *extension.Extension, target *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			target.SpaceID = "space-independent-history"
		}},
		{name: "stale installation generation", mutate: func(_ *testing.T, _ *extension.Extension, target *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			target.InstallationGeneration--
		}},
		{name: "missing record grant", mutate: func(_ *testing.T, p *extension.Extension, _ *modapi.ClaimedInstallationTarget, contract modapi.ClaimedModuleContract) {
			granted := *p.Record.Granted.Storage
			granted.Records = nil
			for _, collection := range p.Record.Granted.Storage.Records {
				if collection != contract.RequiredRecords[0] {
					granted.Records = append(granted.Records, collection)
				}
			}
			p.Record.Granted.Storage = &granted
		}},
		{name: "stale grant digest", mutate: func(_ *testing.T, p *extension.Extension, _ *modapi.ClaimedInstallationTarget, _ modapi.ClaimedModuleContract) {
			p.Record.GrantedDigest = "stale"
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := claimedTestExtension(t)
			contract := claimedTestContract(p)
			target := claimedTestTarget(p, contract)
			tc.mutate(t, p, &target, contract)
			matched, _ := claimedInstallationMatches(p, "space-stable-1", true, target, modapi.PackageEvidence{}, contract, true)
			if matched {
				t.Fatal("invalid installation matched the claimed target")
			}
		})
	}

	t.Run("missing required contribution", func(t *testing.T) {
		p := claimedTestExtension(t)
		contract := claimedTestContract(p)
		target := claimedTestTarget(p, contract)
		point, _, _ := strings.Cut(contract.RequiredContributions[0], "/")
		p.Full.Contributes[point] = []byte(`[]`)
		p.Record.GrantedDigest = extension.Digest(p.Full)
		if matched, _ := claimedInstallationMatches(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true); matched {
			t.Fatal("installation without a required contribution matched")
		}
	})
	t.Run("unsigned or non-official market package", func(t *testing.T) {
		p := claimedTestExtension(t)
		contract := claimedTestContract(p)
		target := claimedTestTarget(p, contract)
		if matched, _ := claimedInstallationMatches(p, target.SpaceID, false, target, modapi.PackageEvidence{}, contract, true); matched {
			t.Fatal("non-official package matched")
		}
	})
	t.Run("package evidence mismatches", func(t *testing.T) {
		p := claimedTestExtension(t)
		contract := claimedTestContract(p)
		target := claimedTestTarget(p, contract)
		for _, evidence := range []modapi.PackageEvidence{
			{PackageVersion: "different"},
			{PackageDigest: "sha256:different"},
		} {
			if matched, _ := claimedInstallationMatches(p, target.SpaceID, true, target, evidence, contract, true); matched {
				t.Fatalf("different approved package evidence matched: %+v", evidence)
			}
		}
	})
}

func TestClaimedModuleSwitchControlsEnablementWithoutRevokingMatch(t *testing.T) {
	p := claimedTestExtension(t)
	contract := claimedTestContract(p)
	target := claimedTestTarget(p, contract)

	matched, enabled := claimedInstallationMatches(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, false)
	if !matched || enabled {
		t.Fatalf("modules switch off: matched=%v enabled=%v, want match retained but disabled", matched, enabled)
	}
	matched, enabled = claimedInstallationMatches(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
	if !matched || !enabled {
		t.Fatalf("modules switch on again: matched=%v enabled=%v, want trusted provider restored", matched, enabled)
	}
}

func TestClaimedInstallationDisabledRecordOrContributionDoesNotRevokeMatch(t *testing.T) {
	p := claimedTestExtension(t)
	contract := claimedTestContract(p)
	target := claimedTestTarget(p, contract)
	p.Record.Enabled = false
	matched, enabled := claimedInstallationMatches(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
	if !matched || enabled {
		t.Fatalf("disabled installation: matched=%v enabled=%v", matched, enabled)
	}

	p = claimedTestExtension(t)
	contract = claimedTestContract(p)
	target = claimedTestTarget(p, contract)
	p.Manifest = p.Full.Without(contract.RequiredContributions[:1])
	matched, enabled = claimedInstallationMatches(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
	if !matched || enabled {
		t.Fatalf("disabled contribution: matched=%v enabled=%v", matched, enabled)
	}
}

func TestClaimedProviderIdentitiesHaveDifferentLifetimes(t *testing.T) {
	first := claimedTestExtension(t)
	firstID := claimedProviderIdentity("manager-a", first)
	second := claimedTestExtension(t)
	second.Record.InstalledAt = first.Record.InstalledAt.Add(time.Microsecond)
	secondID := claimedProviderIdentity("manager-a", second)

	if firstID.DataOwnerRef != secondID.DataOwnerRef || firstID.DataInstallationRef != secondID.DataInstallationRef {
		t.Fatal("reinstall changed the stable business data identity")
	}
	if firstID.InstallationScope == secondID.InstallationScope || firstID.QuickInstallation == secondID.QuickInstallation {
		t.Fatal("reinstall kept the current installation generation")
	}
	if firstID.DeviceInstallationID == secondID.DeviceInstallationID {
		t.Fatal("reinstall kept the phone-visible installation authorization")
	}
	if string(firstID.DeviceInstallationID) == firstID.DataInstallationRef ||
		string(firstID.DeviceInstallationID) == firstID.InstallationScope {
		t.Fatal("device identity aliases a host data or installation identity")
	}
	if strings.Contains(string(firstID.DeviceInstallationID), first.Record.StorageKey()) ||
		strings.Contains(string(firstID.DeviceInstallationID), firstID.InstallationScope) {
		t.Fatal("device identity exposes storage metadata")
	}
}

type testClaimedPolicy struct {
	contract  modapi.ClaimedModuleContract
	ownership modapi.ModuleOwnership
	refreshed []testEvidenceRefresh
}

type testEvidenceRefresh struct {
	ownership modapi.ModuleOwnership
	evidence  modapi.PackageEvidence
	actor     string
}

func (p *testClaimedPolicy) Contract() modapi.ClaimedModuleContract { return p.contract }
func (p *testClaimedPolicy) ModuleOwnershipSnapshot(context.Context) (modapi.ModuleOwnership, error) {
	return p.ownership, nil
}
func (p *testClaimedPolicy) RefreshClaimEvidence(_ context.Context, ownership modapi.ModuleOwnership,
	evidence modapi.PackageEvidence, actor string) error {
	p.refreshed = append(p.refreshed, testEvidenceRefresh{ownership: ownership, evidence: evidence, actor: actor})
	p.ownership.Evidence = evidence
	return nil
}

func TestClaimedModuleCallIsolationBeforeClaim(t *testing.T) {
	ctx := t.Context()
	p := claimedTestExtension(t)
	contract := claimedTestContract(p)
	policy := &testClaimedPolicy{contract: contract, ownership: modapi.ModuleOwnership{
		State: modapi.ModuleOwnershipLegacy, Epoch: 1,
	}}
	manager := &Manager{opts: Options{ClaimedModule: policy}}
	p.Record.Origin = "market:official/example"
	if manager.moduleCallAllowed(ctx, p, false) {
		t.Fatal("unclaimed market installation admitted a formal write")
	}
	p.Record.Origin, p.Record.MarketKey = "", ""
	if !manager.moduleCallAllowed(ctx, p, false) {
		t.Fatal("local development package lost ordinary extension behavior")
	}
	policy.ownership.State = modapi.ModuleOwnershipFrozen
	manager.opts.ClaimedModule = policy
	if manager.moduleCallAllowed(ctx, p, false) {
		t.Fatal("frozen runtime admitted ordinary work")
	}
	p.Record.ID = "unrelated-extension"
	if !manager.moduleCallAllowed(ctx, p, false) {
		t.Fatal("an extension without a claimed-module policy lost ordinary behavior")
	}
}

func TestClaimedModuleSwitchWithholdsContributionsWithoutDisablingRecord(t *testing.T) {
	ctx := t.Context()
	claimed := claimedTestExtension(t)
	claimed.Full.ID = testClaimedID
	contract := claimedTestContract(claimed)
	policy := &testClaimedPolicy{contract: contract, ownership: modapi.ModuleOwnership{
		State: modapi.ModuleOwnershipLegacy, Epoch: 1,
	}}
	h := &Manager{opts: Options{ClaimedModule: policy}}
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	ps := &extensions{h: h, reg: reg, byID: map[string]*hubExtension{}}
	h.extensions = ps

	otherID := "unrelated-extension"
	for _, manifest := range []*extension.Manifest{claimed.Full, func() *extension.Manifest {
		other := claimedTestExtension(t)
		other.Full.ID = otherID
		return other.Full
	}()} {
		if err := reg.AddHubJSON(manifest, nil, true); err != nil {
			t.Fatal(err)
		}
		ps.byID[manifest.ID] = &hubExtension{id: manifest.ID, proc: &host.Proc{}}
	}

	hasUI := func(id string) bool {
		return slices.ContainsFunc(ps.uiPlaces("", "", "web", ""), func(place UIPlace) bool {
			return place.Extension == id && place.ID == "home"
		})
	}
	hasShortcut := func(id string) bool {
		return slices.ContainsFunc(ps.shortcutPlaces(i18n.En, roleAnswer, true), func(place ShortcutPlace) bool {
			return place.Extension == id && place.ID == "water_today"
		})
	}
	scheduler := &scheduler{h: h}
	assertState := func(moduleOn bool) {
		t.Helper()
		if got := hasUI(testClaimedID); got != moduleOn {
			t.Fatalf("claimed ui/home visible=%v, want %v", got, moduleOn)
		}
		if got := hasShortcut(testClaimedID); got != moduleOn {
			t.Fatalf("claimed water_today shortcut visible=%v, want %v", got, moduleOn)
		}
		if !hasUI(otherID) || !hasShortcut(otherID) {
			t.Fatal("switching the claimed module changed an unrelated extension's contributions")
		}

		p := reg.Snapshot(testClaimedID)
		if p == nil {
			t.Fatal("claimed installation registry row was removed")
		}
		if !p.Record.Enabled {
			t.Fatal("module switch persisted or applied Record.Enabled=false")
		}
		if got := h.moduleCallAllowed(ctx, p, false); got != moduleOn {
			t.Fatalf("moduleCallAllowed=%v while module on=%v", got, moduleOn)
		}
		_, gateOK := scheduler.scheduleDeclaredJobs(p, 1)
		if gateOK != moduleOn {
			t.Fatalf("schedule readiness gateOK=%v, want %v", gateOK, moduleOn)
		}
	}

	assertState(true)
	off := moduleswitch.Off(testClaimedID)
	h.moduleSwitch.Store(&off)
	assertState(false)
	on := moduleswitch.Set{}
	h.moduleSwitch.Store(&on)
	assertState(true)
}

// claimedSpaceStore wraps the in-memory extension store with the stable storage-space lookup the claimed-module
// status and evidence refresh use.
type claimedSpaceStore struct {
	*extensionStore
	spaceID string
}

func (s *claimedSpaceStore) ExtensionStorageSpaceID(context.Context, string, time.Time) (string, bool, error) {
	return s.spaceID, true, nil
}

type claimedUpgradeOptions struct {
	manifest func(*extension.Manifest)
	record   func(*extension.Record)
	target   func(*modapi.ClaimedInstallationTarget)
	state    string
	spaceID  string
}

// newClaimedUpgradeHarness loads the real Health manifest (the post-upgrade 0.1.1 shape) as an official installed
// package with the same storage key and installation generation a registry upgrade preserves, then wires the
// claimed-module policy and market verdict exactly as production does.
func newClaimedUpgradeHarness(t *testing.T, opts claimedUpgradeOptions) (
	*Manager, *testClaimedPolicy, modapi.ClaimedInstallationTarget, *extension.Extension) {
	t.Helper()
	ctx := t.Context()
	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)

	raw, err := os.ReadFile("../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	full, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if opts.manifest != nil {
		opts.manifest(full)
	}
	manifestBytes, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	installedAt := time.UnixMicro(1766476800123456).UTC()
	row := extension.Record{
		ID: healthhost.ProviderID, Source: extension.SourceInstalled, Version: full.Version,
		Manifest: manifestBytes, Enabled: true, InstalledAt: installedAt, UpdatedAt: installedAt,
		Granted: full.Permissions, GrantedDigest: extension.Digest(full),
		Origin:    extension.MarketOrigin("official", healthhost.ProviderID),
		MarketKey: key.text, PackageDigest: "sha256:package-new",
	}
	if opts.record != nil {
		opts.record(&row)
	}

	spaceID := opts.spaceID
	if spaceID == "" {
		spaceID = "space-1"
	}
	store := &claimedSpaceStore{extensionStore: newExtensionStore(), spaceID: spaceID}
	if err := store.PutExtension(ctx, row); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	reg := extension.NewRegistry(root, store, nil, 0)
	dir := filepath.Join(root, "installed", row.StorageKey(), row.Version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(ctx); err != nil {
		t.Fatal(err)
	}
	p := reg.SnapshotExact(healthhost.ProviderID)
	if p == nil || p.Problem != "" {
		t.Fatalf("health package did not load cleanly: %+v", p)
	}

	contract := healthhost.ClaimedModule(nil).Contract()
	target := modapi.ClaimedInstallationTarget{
		Extension: contract.ID, StorageKey: row.StorageKey(), SpaceID: modapi.StorageSpaceID(spaceID),
		InstallationGeneration: installedAt.UnixMicro(),
	}
	if opts.target != nil {
		opts.target(&target)
	}
	state := opts.state
	if state == "" {
		state = modapi.ModuleOwnershipClaimed
	}
	policy := &testClaimedPolicy{
		contract: contract,
		ownership: modapi.ModuleOwnership{
			State: state, Epoch: 3, Target: target,
			Evidence: modapi.PackageEvidence{PackageVersion: "0.1.0", PackageDigest: "sha256:package-old"},
		},
	}
	h := &Manager{
		opts:  Options{ClaimedModule: policy, Store: store, Logf: t.Logf},
		store: store,
		extensions: &extensions{
			reg: reg,
			markets: markets{loaded: true, byID: map[string]*marketState{
				"official": {rec: extension.MarketRecord{
					ID: "official", Spec: "github:example/plugins", SigningKey: key.text,
					Signature: extension.MarketSignature{
						State: extension.SigSigned, KeyID: keyIDText(t, key.text),
					},
				}},
			}},
		},
	}
	return h, policy, target, p
}

func TestClaimedModuleEvidenceRefreshOnOfficialUpgrade(t *testing.T) {
	h, policy, _, p := newClaimedUpgradeHarness(t, claimedUpgradeOptions{})
	ctx := t.Context()

	before, err := h.moduleProviderStatus(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if before.Matched {
		t.Fatal("stale 0.1.0 evidence must not match the upgraded 0.1.1 package")
	}

	h.refreshClaimedModuleEvidenceAfterUpgrade(ctx, p, "admin UI")
	if len(policy.refreshed) != 1 {
		t.Fatalf("refresh calls = %d, want 1: %+v", len(policy.refreshed), policy.refreshed)
	}
	call := policy.refreshed[0]
	if call.evidence.PackageVersion != p.Record.Version ||
		call.evidence.PackageDigest != p.Record.PackageDigest || call.actor != "admin UI" {
		t.Fatalf("refresh payload = %+v, want %s/%s by admin UI", call.evidence, p.Record.Version, p.Record.PackageDigest)
	}

	status, err := h.moduleProviderStatus(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Matched || !status.Enabled {
		t.Fatalf("after verified upgrade status = %+v, want matched and enabled", status)
	}
	if status.Provider == nil || status.Provider.Version != p.Record.Version ||
		status.Provider.PackageDigest != p.Record.PackageDigest {
		t.Fatalf("provider = %+v, want the upgraded package", status.Provider)
	}
}

func TestClaimedModuleEvidenceRefreshIdempotentWhenEvidenceCurrent(t *testing.T) {
	h, policy, _, p := newClaimedUpgradeHarness(t, claimedUpgradeOptions{})
	policy.ownership.Evidence = modapi.PackageEvidence{
		PackageVersion: p.Record.Version, PackageDigest: p.Record.PackageDigest,
	}
	h.refreshClaimedModuleEvidenceAfterUpgrade(t.Context(), p, "admin UI")
	if len(policy.refreshed) != 0 {
		t.Fatalf("an already-current evidence pin must not be rewritten: %+v", policy.refreshed)
	}
}

func TestClaimedModuleEvidenceRefreshRefusesInvalidUpgrades(t *testing.T) {
	tests := []struct {
		name string
		opts claimedUpgradeOptions
	}{
		{name: "non-official source", opts: claimedUpgradeOptions{
			record: func(r *extension.Record) { r.Origin = ""; r.MarketKey = "" },
		}},
		{name: "tampered granted digest", opts: claimedUpgradeOptions{
			record: func(r *extension.Record) { r.GrantedDigest = "tampered-digest" },
		}},
		{name: "changed installation generation", opts: claimedUpgradeOptions{
			target: func(target *modapi.ClaimedInstallationTarget) { target.InstallationGeneration++ },
		}},
		{name: "missing required record grant", opts: claimedUpgradeOptions{
			record: func(r *extension.Record) {
				granted := *r.Granted.Storage
				granted.Records = slices.DeleteFunc(slices.Clone(granted.Records), func(c string) bool {
					return c == "entries"
				})
				r.Granted.Storage = &granted
			},
		}},
		{name: "missing required contribution", opts: claimedUpgradeOptions{
			manifest: func(m *extension.Manifest) { delete(m.Contributes, "shortcuts") },
		}},
		{name: "different storage space", opts: claimedUpgradeOptions{
			spaceID: "other-space",
			target:  func(target *modapi.ClaimedInstallationTarget) { target.SpaceID = "space-1" },
		}},
		{name: "ownership frozen", opts: claimedUpgradeOptions{
			state: modapi.ModuleOwnershipFrozen,
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, policy, _, p := newClaimedUpgradeHarness(t, tc.opts)
			h.refreshClaimedModuleEvidenceAfterUpgrade(t.Context(), p, "admin UI")
			if len(policy.refreshed) != 0 {
				t.Fatalf("invalid upgrade refreshed evidence: %+v", policy.refreshed)
			}
			status, err := h.moduleProviderStatus(t.Context(), policy)
			if err != nil {
				t.Fatal(err)
			}
			if status.Matched {
				t.Fatalf("invalid upgrade matched after refresh refusal: %+v", status)
			}
		})
	}
}

// While a takeover is frozen its package stays: neither the owner nor the hub replaces it, and it keeps running. Before
// and after one, updates go as ever.
func TestFrozenTakeoverKeepsItsPackage(t *testing.T) {
	h, mux, phone, mk, dir, mid := upgradeHub(t)
	policy := &testClaimedPolicy{contract: modapi.ClaimedModuleContract{ID: "example-ui"}, ownership: modapi.ModuleOwnership{State: modapi.ModuleOwnershipLegacy}}
	h.opts.ClaimedModule = policy
	autoUpgradeTo(t, h, mk, dir, mid, "1.1.0")
	policy.ownership.State = modapi.ModuleOwnershipFrozen
	run := h.extensions.get("example-ui")
	setUIVersion(t, dir, "1.2.0")
	mk.publish(dir)
	if _, err := h.marketRead(t.Context(), mid); err != nil {
		t.Fatal(err)
	}
	h.extensionUpgrades().upgrade(t.Context())
	if up := upgradeOf(t, mux, phone); up["state"] != upgradeWaitingIdle || !strings.Contains(fmt.Sprint(up["detail"]), "中止迁移") {
		t.Fatalf("automatic update: %v", up)
	}
	_, pv := call(t, mux, "POST", "/api/v1/plugins/-/catalog/preview", phone, fmt.Sprintf(`{"market": %q, "plugin": "example-ui", "upgrade": "example-ui"}`, mid))
	consent := fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q}`, pv["preview_id"], pv["permissions_digest"])
	for path, body := range map[string]string{"upgrade": consent, "rollback": ""} {
		if code, out := call(t, mux, "POST", "/api/v1/plugins/example-ui/-/"+path, phone, body); code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "中止迁移") {
			t.Fatalf("%s while frozen: %d %v", path, code, out)
		}
	}
	if installedVersion(h) != "1.1.0" || h.extensions.get("example-ui") != run || !run.proc.Idle() {
		t.Fatalf("a refused update left %s", installedVersion(h))
	}
	policy.ownership.State = modapi.ModuleOwnershipClaimed
	autoUpgradeTo(t, h, mk, dir, mid, "1.3.0")
}

func TestConverterStartsOnlyTheCheckedPackage(t *testing.T) {
	h, _, target, p := newClaimedUpgradeHarness(t, claimedUpgradeOptions{})
	checked := db.HealthMigrationTarget{Extension: string(target.Extension), StorageKey: target.StorageKey, InstallationGeneration: target.InstallationGeneration,
		InstallationID: "install", PackageVersion: p.Record.Version}
	for digest, replaced := range map[string]bool{"sha256:package-old": true, p.Record.PackageDigest: false} { // the fixture has no program to start
		checked.PackageDigest = digest
		if _, err := h.StartOfflineMigrationConverter(t.Context(), checked, "", ""); err == nil || strings.Contains(err.Error(), "no longer the installed one") != replaced {
			t.Fatalf("package %s = %v", digest, err)
		}
	}
}

// A frozen takeover also keeps its installation: neither removing it, alone or with its pack, nor attaching another
// program is begun, and what depends on it stays on. Once it is undone both work.
func TestFrozenTakeoverKeepsItsInstallation(t *testing.T) {
	shortHostTimings(t)
	h, _ := extensionTestHub(t)
	mux, master := h.routes(), h.cfg.Token
	manifest := installAttachable(t, h, mux)
	installForTest(t, h, declarativePackage(t, `{"manifest_version":1,"id":"both","name":"both","version":"1.0.0","extension_pack":[{"id":"scoped"}]}`))
	installForTest(t, h, bundleGraphPackage(t, "user", "1.0.0", extension.Dependency{ID: "scoped", Version: ">=1.0.0"}))
	installForTest(t, h, bundleGraphPackage(t, "free", "1.0.0"))
	rpcSock, httpSock, _, _ := startAttached(t, shortSocketDir(t), manifest, "1.0.0")
	attach := fmt.Sprintf(`{"source": "remote:rpc=%s,http=%s"}`, rpcSock, httpSock)
	policy := &testClaimedPolicy{contract: modapi.ClaimedModuleContract{ID: "scoped"}, ownership: modapi.ModuleOwnership{State: modapi.ModuleOwnershipFrozen}}
	h.opts.ClaimedModule = policy
	before := h.extensions.reg.SnapshotExact("scoped").Record
	for _, c := range [][3]string{{"DELETE", "scoped/-/?cascade=1", ""}, {"DELETE", "both/-/?members=1&cascade=1", ""}, {"POST", "scoped/-/attach", attach}} {
		if code, out := call(t, mux, c[0], "/api/v1/extensions/"+c[1], master, c[2]); code < 400 || !strings.Contains(fmt.Sprint(out["error"]), "中止迁移") {
			t.Fatalf("%s %s while frozen: %d %v", c[0], c[1], code, out)
		}
	}
	if after := h.extensions.reg.SnapshotExact("scoped").Record; !after.UpdatedAt.Equal(before.UpdatedAt) || after.Remote != nil ||
		h.extensions.reg.Get("both") == nil || !h.extensions.reg.Get("user").Record.Enabled {
		t.Fatalf("a refusal changed %+v to %+v", before, after)
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/extensions/free/-/", master, ""); code != 200 {
		t.Fatalf("another extension: %d %v", code, out)
	}
	policy.ownership.State = modapi.ModuleOwnershipLegacy
	for _, c := range [][3]string{{"POST", "scoped/-/attach", attach}, {"POST", "scoped/-/detach", ""}, {"DELETE", "both/-/?members=1&cascade=1", ""}} {
		if code, out := call(t, mux, c[0], "/api/v1/extensions/"+c[1], master, c[2]); code != 200 {
			t.Fatalf("%s %s after the undo: %d %v", c[0], c[1], code, out)
		}
	}
}
