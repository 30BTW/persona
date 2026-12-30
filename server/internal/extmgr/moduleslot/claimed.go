package moduleslot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

// MatchesInstallation checks the pinned package and installation. Individual
// contribution switches affect only the features offered to the owner.
func MatchesInstallation(p *extension.Extension, spaceID modapi.StorageSpaceID, official bool,
	target modapi.ClaimedInstallationTarget, evidence modapi.PackageEvidence,
	contract modapi.ClaimedModuleContract, moduleOn bool) (matched, enabled bool) {
	if !MatchesTarget(p, spaceID, official, target, contract) ||
		(evidence.PackageVersion != "" && evidence.PackageVersion != p.Record.Version) ||
		(evidence.PackageDigest != "" && evidence.PackageDigest != p.Record.PackageDigest) {
		return false, false
	}
	return true, p.Record.Enabled && moduleOn
}

// MatchesTarget checks the invariants that survive an official in-place upgrade.
// The package evidence may rotate only after this succeeds.
func MatchesTarget(p *extension.Extension, spaceID modapi.StorageSpaceID, official bool,
	target modapi.ClaimedInstallationTarget, contract modapi.ClaimedModuleContract) bool {
	return MatchesPackage(p, official, target, contract) &&
		target.SpaceID == spaceID && target.InstallationGeneration == p.Record.InstalledAt.UTC().UnixMicro()
}

// MatchesPackage checks the stable identity and the current package's eligibility.
// Only an explicit owner restore may bind a new generation to the original space.
func MatchesPackage(p *extension.Extension, official bool,
	target modapi.ClaimedInstallationTarget, contract modapi.ClaimedModuleContract) bool {
	return p != nil && p.Full != nil && p.Problem == "" && official && p.Record.Remote == nil &&
		p.Record.ID == string(contract.ID) && target.Extension == contract.ID &&
		target.StorageKey == p.Record.StorageKey() && target.SpaceID != "" && target.InstallationGeneration > 0 &&
		GrantsComplete(p, contract) && ContributionsComplete(p.Full, contract)
}

// DevelopmentPackage reports a locally built development/test package, which has no market origin and may retain ordinary
// extension behavior. Any market-origin package is a possible takeover target and stays isolated until an explicit claim,
// including when the current market cannot be read; provenance failure must not fail open.
func DevelopmentPackage(contract modapi.ClaimedModuleContract, record extension.Record) bool {
	return contract.AllowUnclaimedDevelopment && record.Origin == "" && record.MarketKey == ""
}

// GrantsComplete checks a loaded installation against its own approved manifest
// and the host's required collections. Extra grants are allowed.
func GrantsComplete(p *extension.Extension, contract modapi.ClaimedModuleContract) bool {
	if p.Record.Source != extension.SourceInstalled || !p.Full.Runtime.SpeaksRPC() ||
		p.Record.GrantedDigest == "" || p.Record.GrantedDigest != extension.Digest(p.Full) {
		return false
	}
	for _, collection := range contract.RequiredRecords {
		if !p.Record.Granted.Storage.AllowsRecord(extension.RecordCollection(collection)) {
			return false
		}
	}
	return true
}

// ContributionsComplete checks the declarations in the full package manifest.
func ContributionsComplete(manifest *extension.Manifest, contract modapi.ClaimedModuleContract) bool {
	for _, required := range contract.RequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if manifest == nil || !slices.Contains(manifest.Items(point), id) {
			return false
		}
	}
	return true
}

// RestoreRequest binds the original space to the verified installation shown
// to the owner. It stays stable on retries and changes with the installation.
func RestoreRequest(managerID string, p *extension.Extension, ownership modapi.ModuleOwnership) (source, requestID string) {
	source = string(ownership.Target.SpaceID)
	binding, _ := json.Marshal([]any{managerID, ownership.Epoch, source, p.Record.StorageKey(), p.Record.InstalledAt.UnixMicro(), p.Record.PackageDigest})
	sum := sha256.Sum256(binding)
	return source, hex.EncodeToString(sum[:])
}
