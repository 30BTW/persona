package extmgr

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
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
}

func (p testClaimedPolicy) Contract() modapi.ClaimedModuleContract { return p.contract }
func (p testClaimedPolicy) ModuleOwnershipSnapshot(context.Context) (modapi.ModuleOwnership, error) {
	return p.ownership, nil
}

func TestClaimedModuleCallIsolationBeforeClaim(t *testing.T) {
	ctx := t.Context()
	p := claimedTestExtension(t)
	contract := claimedTestContract(p)
	policy := testClaimedPolicy{contract: contract, ownership: modapi.ModuleOwnership{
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
	policy := testClaimedPolicy{contract: contract, ownership: modapi.ModuleOwnership{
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
