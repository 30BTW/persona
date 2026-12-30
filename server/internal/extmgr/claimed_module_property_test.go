package extmgr

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

// drawContributionsOff switches off any of the contributions the contract requires, all of them included. The package
// goes on declaring them (p.Full).
func drawContributionsOff(rt *rapid.T, p *extension.Extension, contract modapi.ClaimedModuleContract) []string {
	all := rapid.SampledFrom([]bool{false, false, false, true}).Draw(rt, "all-off")
	var off []string
	for _, contribution := range contract.RequiredContributions {
		if rapid.Bool().Draw(rt, contribution+" off") || all {
			off = append(off, contribution)
		}
	}
	p.Manifest = p.Full.Without(off)
	return off
}

// TestClaimedInstallationMatchesRapidProperty mutates one stable identity, provenance or evidence dimension at a time,
// and independently of it and of each other what the owner switched off, both switches, the declared contributions and
// the granted records. The match gate must fail closed for every non-equivalent mutation and never for a contribution
// that is only off; a match can be written to exactly while the extension and the module are on.
func TestClaimedInstallationMatchesRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := claimedTestExtension(t)
		contract := claimedTestContract(p)
		contract.RequiredContributions = healthhost.ClaimedModule(nil).Contract().RequiredContributions
		target := claimedTestTarget(p, contract)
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
		off := drawContributionsOff(rt, p, contract)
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

		matched, enabled := claimedInstallationMatches(p, spaceID, dimension != "official", target,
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

// TestClaimedEvidenceRefreshRapidAdmission varies authority state, epoch, evidence and stable target/grant facts.
// Refresh is an atomic evidence rotation only: it must never run from non-CLAIMED states, stale epochs, current
// evidence, or any broken installation invariant.
func TestClaimedEvidenceRefreshRapidAdmission(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h, policy, target, p := newClaimedUpgradeHarness(t, claimedUpgradeOptions{
			state: modapi.ModuleOwnershipClaimed,
		})

		authorityState := rapid.SampledFrom([]string{
			modapi.ModuleOwnershipClaimed, modapi.ModuleOwnershipLegacy,
			modapi.ModuleOwnershipFrozen, "",
		}).Draw(rt, "authority-state")
		policy.ownership.State = authorityState

		epochMode := rapid.SampledFrom([]string{"valid", "zero", "negative"}).Draw(rt, "epoch")
		switch epochMode {
		case "zero":
			policy.ownership.Epoch = 0
		case "negative":
			policy.ownership.Epoch = -1
		}

		evidenceMode := rapid.SampledFrom([]string{"stale-version", "stale-digest", "current", "empty"}).Draw(rt, "evidence")
		switch evidenceMode {
		case "current":
			policy.ownership.Evidence = modapi.PackageEvidence{
				PackageVersion: p.Record.Version, PackageDigest: p.Record.PackageDigest,
			}
		case "empty":
			policy.ownership.Evidence = modapi.PackageEvidence{}
		case "stale-digest":
			policy.ownership.Evidence.PackageDigest = "sha256:package-old"
		}

		off := drawContributionsOff(rt, p, policy.contract) // an upgrade keeps what the owner switched off
		dimension := rapid.SampledFrom([]string{
			"valid", "target-extension", "storage-key", "space", "generation", "grant-digest",
			"record-grant", "contribution", "source", "remote", "problem",
		}).Draw(rt, "invariant")
		switch dimension {
		case "target-extension":
			target.Extension = "other-provider"
			policy.ownership.Target = target
		case "storage-key":
			target.StorageKey += "-other"
			policy.ownership.Target = target
		case "space":
			target.SpaceID = "other-space"
			policy.ownership.Target = target
		case "generation":
			target.InstallationGeneration--
			policy.ownership.Target = target
		case "grant-digest":
			p.Record.GrantedDigest = "tampered"
		case "record-grant":
			granted := *p.Record.Granted.Storage
			granted.Records = nil
			for _, collection := range p.Record.Granted.Storage.Records {
				if collection != policy.contract.RequiredRecords[0] {
					granted.Records = append(granted.Records, collection)
				}
			}
			p.Record.Granted.Storage = &granted
		case "contribution":
			point, _, _ := strings.Cut(policy.contract.RequiredContributions[0], "/")
			p.Full.Contributes[point] = []byte(`[]`)
		case "source":
			p.Record.Origin = ""
			p.Record.MarketKey = ""
		case "remote":
			p.Record.Remote = &extension.Remote{Package: true, RPCSocket: "attach.sock"}
		case "problem":
			p.Problem = "missing program"
		}

		wantRefresh := authorityState == modapi.ModuleOwnershipClaimed &&
			policy.ownership.Epoch > 0 &&
			evidenceMode != "current" &&
			dimension == "valid"

		h.refreshClaimedModuleEvidenceAfterUpgrade(t.Context(), p, "rapid property")
		if got := len(policy.refreshed); got != map[bool]int{true: 1, false: 0}[wantRefresh] {
			rt.Fatalf("state=%s epoch=%d evidence=%s dimension=%s off=%v refresh calls=%d want=%v",
				authorityState, policy.ownership.Epoch, evidenceMode, dimension, off, got, wantRefresh)
		}
		if wantRefresh {
			refresh := policy.refreshed[0]
			if refresh.evidence.PackageVersion != p.Record.Version ||
				refresh.evidence.PackageDigest != p.Record.PackageDigest ||
				refresh.actor != "rapid property" ||
				refresh.ownership.State != modapi.ModuleOwnershipClaimed {
				rt.Fatalf("refresh payload = %+v", refresh)
			}
		}
	})
}

// TestStartupReconciliationUsesSameFailClosedEvidenceGate proves the load-time entry point exists and applies the
// same atomic evidence rotation as the live upgrade callback.
func TestStartupReconciliationUsesSameFailClosedEvidenceGate(t *testing.T) {
	h, policy, _, p := newClaimedUpgradeHarness(t, claimedUpgradeOptions{
		state: modapi.ModuleOwnershipClaimed,
	})
	h.reconcileClaimedModuleEvidenceAfterLoad(t.Context())
	if len(policy.refreshed) != 1 {
		t.Fatalf("startup reconciliation calls=%d, want 1", len(policy.refreshed))
	}
	if policy.refreshed[0].evidence.PackageDigest != p.Record.PackageDigest {
		t.Fatalf("startup evidence=%+v, want current package digest", policy.refreshed[0].evidence)
	}

	// A second load is idempotent: the registry callback and startup must not rewrite an already-current pin.
	h.reconcileClaimedModuleEvidenceAfterLoad(t.Context())
	if len(policy.refreshed) != 1 {
		t.Fatalf("second startup reconciliation calls=%d, want 1", len(policy.refreshed))
	}
}
