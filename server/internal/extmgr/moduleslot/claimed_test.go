package moduleslot

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/testkit/claimtest"
	"pgregory.net/rapid"
)

const claimManifest = "../../../../extensions/health/persona-extension.json"

func TestClaimedInstallationMatchesExactTarget(t *testing.T) {
	p := claimtest.Installed(t, claimManifest)
	contract := claimtest.Contract(p)
	target := claimtest.Target(p, contract)
	matched, enabled := MatchesInstallation(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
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
			p := claimtest.Installed(t, claimManifest)
			contract := claimtest.Contract(p)
			target := claimtest.Target(p, contract)
			tc.mutate(t, p, &target, contract)
			matched, _ := MatchesInstallation(p, "space-stable-1", true, target, modapi.PackageEvidence{}, contract, true)
			if matched {
				t.Fatal("invalid installation matched the claimed target")
			}
		})
	}

	t.Run("missing required contribution", func(t *testing.T) {
		p := claimtest.Installed(t, claimManifest)
		contract := claimtest.Contract(p)
		target := claimtest.Target(p, contract)
		point, _, _ := strings.Cut(contract.RequiredContributions[0], "/")
		p.Full.Contributes[point] = []byte(`[]`)
		p.Record.GrantedDigest = extension.Digest(p.Full)
		if matched, _ := MatchesInstallation(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true); matched {
			t.Fatal("installation without a required contribution matched")
		}
	})
	t.Run("unsigned or non-official market package", func(t *testing.T) {
		p := claimtest.Installed(t, claimManifest)
		contract := claimtest.Contract(p)
		target := claimtest.Target(p, contract)
		if matched, _ := MatchesInstallation(p, target.SpaceID, false, target, modapi.PackageEvidence{}, contract, true); matched {
			t.Fatal("non-official package matched")
		}
	})
	t.Run("package evidence mismatches", func(t *testing.T) {
		p := claimtest.Installed(t, claimManifest)
		contract := claimtest.Contract(p)
		target := claimtest.Target(p, contract)
		for _, evidence := range []modapi.PackageEvidence{
			{PackageVersion: "different"},
			{PackageDigest: "sha256:different"},
		} {
			if matched, _ := MatchesInstallation(p, target.SpaceID, true, target, evidence, contract, true); matched {
				t.Fatalf("different approved package evidence matched: %+v", evidence)
			}
		}
	})
}

func TestClaimedModuleSwitchControlsEnablementWithoutRevokingMatch(t *testing.T) {
	p := claimtest.Installed(t, claimManifest)
	contract := claimtest.Contract(p)
	target := claimtest.Target(p, contract)

	matched, enabled := MatchesInstallation(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, false)
	if !matched || enabled {
		t.Fatalf("modules switch off: matched=%v enabled=%v, want match retained but disabled", matched, enabled)
	}
	matched, enabled = MatchesInstallation(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
	if !matched || !enabled {
		t.Fatalf("modules switch on again: matched=%v enabled=%v, want trusted provider restored", matched, enabled)
	}
}

func TestClaimedInstallationSwitchesDoNotRevokeMatch(t *testing.T) {
	p := claimtest.Installed(t, claimManifest)
	contract := claimtest.Contract(p)
	target := claimtest.Target(p, contract)
	p.Record.Enabled = false
	matched, enabled := MatchesInstallation(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
	if !matched || enabled {
		t.Fatalf("disabled installation: matched=%v enabled=%v", matched, enabled)
	}

	p = claimtest.Installed(t, claimManifest)
	contract = claimtest.Contract(p)
	target = claimtest.Target(p, contract)
	p.Manifest = p.Full.Without(contract.RequiredContributions[:1])
	matched, enabled = MatchesInstallation(p, target.SpaceID, true, target, modapi.PackageEvidence{}, contract, true)
	if !matched || !enabled {
		t.Fatalf("one contribution switched off: matched=%v enabled=%v", matched, enabled)
	}
}

// Vary the two master switches and each active contribution independently of
// the package declarations, record grants, installation identity and evidence.
func TestClaimedInstallationMatchesRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := claimtest.Installed(t, claimManifest)
		contract := claimtest.Contract(p)
		contract.RequiredContributions = healthhost.ClaimedModule(nil).Contract().RequiredContributions
		target := claimtest.Target(p, contract)
		// The host resolves the stable space independently from the persisted target; mutating the target must not
		// also mutate the caller's observed space argument.
		spaceID := target.SpaceID
		evidence := modapi.PackageEvidence{PackageVersion: p.Record.Version, PackageDigest: p.Record.PackageDigest}
		if rapid.Bool().Draw(rt, "empty-evidence") {
			evidence = modapi.PackageEvidence{}
		}
		mostly, seldom := []bool{true, true, true, false}, []bool{false, false, false, true}
		moduleOn := rapid.SampledFrom(mostly).Draw(rt, "module-on")
		p.Record.Enabled = rapid.SampledFrom(mostly).Draw(rt, "extension-on")
		wantMatched := true
		if rapid.SampledFrom(seldom).Draw(rt, "contribution-missing") {
			missing := rapid.SampledFrom(contract.RequiredContributions).Draw(rt, "missing-contribution")
			p.Full = p.Full.Without([]string{missing})
			p.Record.GrantedDigest = extension.Digest(p.Full) // only the missing contribution is wrong
			wantMatched = false
		}
		if rapid.SampledFrom(seldom).Draw(rt, "grant-missing") {
			missing := rapid.SampledFrom(contract.RequiredRecords).Draw(rt, "missing-grant")
			granted := *p.Record.Granted.Storage
			granted.Records = slices.DeleteFunc(slices.Clone(granted.Records), func(c string) bool { return c == missing })
			p.Record.Granted.Storage = &granted
			wantMatched = false
		}
		off := claimtest.DrawContributionsOff(rt, p, contract)
		dimension := "none"
		if rapid.Bool().Draw(rt, "mutated") {
			dimension = rapid.SampledFrom([]string{
				"evidence-version", "evidence-digest", "official", "source", "remote", "problem",
				"target-extension", "storage-key", "space", "generation", "grant-digest",
			}).Draw(rt, "dimension")
		}

		switch dimension {
		case "evidence-version":
			evidence.PackageVersion = p.Record.Version + "-wrong"
			wantMatched = false
		case "evidence-digest":
			evidence.PackageDigest = "sha256:wrong"
			wantMatched = false
		case "official":
			wantMatched = false
		case "source":
			p.Record.Source = extension.SourceHubJSON
			wantMatched = false
		case "remote":
			p.Record.Remote = &extension.Remote{Package: true, RPCSocket: "attach.sock"}
			wantMatched = false
		case "problem":
			p.Problem = "missing program"
			wantMatched = false
		case "target-extension":
			target.Extension = "other-provider"
			wantMatched = false
		case "storage-key":
			target.StorageKey += "-other"
			wantMatched = false
		case "space":
			target.SpaceID = "other-space"
			wantMatched = false
		case "generation":
			target.InstallationGeneration--
			wantMatched = false
		case "grant-digest":
			p.Record.GrantedDigest = "stale-digest"
			wantMatched = false
		}

		matched, enabled := MatchesInstallation(p, spaceID, dimension != "official", target,
			evidence, contract, moduleOn)
		if matched != wantMatched {
			rt.Fatalf("dimension=%s off=%v matched=%v, want %v", dimension, off, matched, wantMatched)
		}
		if want := wantMatched && p.Record.Enabled && moduleOn; enabled != want {
			rt.Fatalf("dimension=%s off=%v extension=%v module=%v enabled=%v, want %v",
				dimension, off, p.Record.Enabled, moduleOn, enabled, want)
		}
	})
}
