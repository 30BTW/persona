package extmgr

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

type recordSpaceStore interface {
	ExtensionStorageSpaceID(context.Context, string, time.Time) (string, bool, error)
}

func (h *Manager) claimedModuleFor(id string) modapi.ClaimedModulePolicy {
	if h == nil || h.opts.ClaimedModule == nil || h.opts.ClaimedModule.Contract().ID != modapi.ModuleID(id) {
		return nil
	}
	return h.opts.ClaimedModule
}

// checkPackageSwap says why the installation of id may not be replaced, removed or attached now, nil when it may: a
// frozen takeover can only be finished with the package it is pinned to, and undone while that is installed. The caller
// holds packageMu, a freeze does not: one that starts meanwhile fails on the changed package, or can still be undone.
func (h *Manager) checkPackageSwap(ctx context.Context, id string) error {
	return h.checkPackageChange(ctx, id, false)
}

// Refuse a destructive uninstall before moving files, disabling dependents or
// removing a pack member. The storage transaction protects the actual rows.
func (h *Manager) checkPackageChange(ctx context.Context, id string, deleteData bool) error {
	policy := h.claimedModuleFor(id)
	if policy == nil {
		return nil
	}
	ownership, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return err
	}
	if deleteData && ownership.State == modapi.ModuleOwnershipClaimed {
		return i18n.Err("extension-storage.claimed")
	}
	if ownership.State == modapi.ModuleOwnershipFrozen {
		return i18n.Err("extension-status.takeover_unfinished")
	}
	return nil
}

// claimedModuleContributes applies the module switch only to the configured ownership-protected module. Other
// extensions keep their ordinary record and contribution visibility; the claimed record itself is never disabled.
func (h *Manager) claimedModuleContributes(id string) bool {
	policy := h.claimedModuleFor(id)
	return policy == nil || h.modules().On(string(policy.Contract().ID))
}

// ModuleProviderStatus verifies the exact target named by the configured module policy. It does not add that module
// to a generic provider list, and a running process is never proof of ownership.
func (h *Manager) ModuleProviderStatus(ctx context.Context) (modapi.InstallationProviderStatus, error) {
	if h == nil || h.opts.ClaimedModule == nil {
		// Older stores and unit-test doubles predate the authority row and retain the legacy behavior.
		return modapi.InstallationProviderStatus{Authority: modapi.ModuleOwnershipLegacy}, nil
	}
	return h.moduleProviderStatus(ctx, h.opts.ClaimedModule)
}

func (h *Manager) moduleProviderStatus(ctx context.Context, policy modapi.ClaimedModulePolicy) (modapi.InstallationProviderStatus, error) {
	contract := policy.Contract()
	authority, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return modapi.InstallationProviderStatus{}, err
	}
	status := modapi.InstallationProviderStatus{Authority: authority.State, Epoch: authority.Epoch}
	if authority.State != modapi.ModuleOwnershipClaimed || h.extensions == nil {
		return status, nil
	}
	p, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(string(contract.ID))
	if p == nil || p.Full == nil {
		return status, nil
	}
	spaces, ok := h.opts.Store.(recordSpaceStore)
	if !ok {
		return status, errors.New("claimed module target cannot be matched to a storage space")
	}
	spaceID, found, err := spaces.ExtensionStorageSpaceID(ctx, p.Record.StorageKey(), p.Record.InstalledAt)
	if err != nil {
		return status, err
	}
	if !found {
		spaceID = ""
	}
	var official bool
	if authority.Evidence.PackageDigest != "" {
		official = h.installedOfficialPackage(ctx, p.Record)
	} else {
		// Claims without a pinned package digest still require a trusted catalog.
		official = officialPackage(p.Record, h.signedMarketSpec(ctx))
	}
	matched, enabled := moduleslot.MatchesInstallation(p, modapi.StorageSpaceID(spaceID), official, authority.Target, authority.Evidence,
		contract, h.modules().On(string(contract.ID)))
	status.Matched, status.Enabled = matched, enabled
	if !matched {
		return status, nil
	}
	generation := p.Record.InstalledAt.UTC().UnixMicro()
	identity := claimedProviderIdentity(h.opts.ManagerID, p)
	provider := &modapi.InstallationProvider{
		Extension: string(contract.ID), StorageKey: p.Record.StorageKey(), SpaceID: modapi.StorageSpaceID(spaceID),
		InstallationGeneration: generation, Version: p.Record.Version, PackageDigest: p.Record.PackageDigest,
		Identity: identity,
	}
	status.Provider = provider
	if enabled {
		slot := Installation{host: h, provider: p, epoch: epoch}
		if runtime := slot.activeRuntime(); runtime != nil && runtime.proc != nil {
			status.Active = true
			provider.Identity.Run = strconv.FormatUint(runtime.proc.Generation(), 10)
		}
	}
	return status, nil
}

// reconcileClaimedModuleEvidenceAfterLoad repairs the one in-memory upgrade callback that can be lost when the process
// exits after Registry.Load commits a package but before its change handler refreshes claim evidence. It uses the same
// fail-closed stable invariants and atomic adapter CAS as the live upgrade path; it never changes ownership or enables
// a module.
func (h *Manager) reconcileClaimedModuleEvidenceAfterLoad(ctx context.Context) {
	if h == nil || h.opts.ClaimedModule == nil || h.extensions == nil || h.extensions.reg == nil {
		return
	}
	p := h.extensions.reg.SnapshotExact(string(h.opts.ClaimedModule.Contract().ID))
	if p == nil {
		return
	}
	h.refreshClaimedModuleEvidenceAfterUpgrade(ctx, p, "startup reconciliation")
}

// An in-place upgrade may rotate package evidence only for the same installation
// and space. The authority transaction checks the target and epoch again, keeps
// the original authorization and audits the change. A reinstall needs owner restore.
func (h *Manager) refreshClaimedModuleEvidenceAfterUpgrade(ctx context.Context, p *extension.Extension, actor string) {
	if h == nil || p == nil || h.opts.ClaimedModule == nil {
		return
	}
	policy := h.opts.ClaimedModule
	contract := policy.Contract()
	if p.Record.ID != string(contract.ID) {
		return
	}
	ownership, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		h.logf("claimed module %s: evidence refresh skipped: ownership read failed: %v", contract.ID, err)
		return
	}
	if ownership.State != modapi.ModuleOwnershipClaimed || ownership.Epoch <= 0 {
		return
	}
	if ownership.Evidence.PackageVersion == p.Record.Version &&
		ownership.Evidence.PackageDigest == p.Record.PackageDigest {
		return
	}
	spaces, ok := h.opts.Store.(recordSpaceStore)
	if !ok {
		h.logf("claimed module %s: evidence refresh skipped: manager store cannot resolve storage spaces", contract.ID)
		return
	}
	spaceID, found, err := spaces.ExtensionStorageSpaceID(ctx, p.Record.StorageKey(), p.Record.InstalledAt)
	if err != nil {
		h.logf("claimed module %s: evidence refresh skipped: storage space read failed: %v", contract.ID, err)
		return
	}
	if !found {
		spaceID = ""
	}
	official := officialPackage(p.Record, h.signedMarketSpec(ctx))
	if !moduleslot.MatchesTarget(p, modapi.StorageSpaceID(spaceID), official, ownership.Target, contract) {
		h.logf("claimed module %s: evidence refresh refused: the upgraded installation failed claim invariants", contract.ID)
		return
	}
	if p.Record.Version == "" || p.Record.PackageDigest == "" {
		h.logf("claimed module %s: evidence refresh refused: the upgraded package has no version or digest", contract.ID)
		return
	}
	evidence := modapi.PackageEvidence{PackageVersion: p.Record.Version, PackageDigest: p.Record.PackageDigest}
	if err := policy.RefreshClaimEvidence(ctx, ownership, evidence, actor); err != nil {
		h.logf("claimed module %s: evidence refresh failed: %v", contract.ID, err)
	}
}

// claimedProviderIdentity derives each identity only for its own purpose. The stable record refs do not contain the
// installation timestamp; the quick/scope and device pseudonyms do, so a reinstall invalidates old device consent and
// quick tickets without changing the durable business namespace.
func claimedProviderIdentity(managerID string, p *extension.Extension) modapi.InstallationIdentity {
	ownerRef, dataInstallationRef := recordInitializationRefs(managerID, p.Record.StorageKey())
	generation := p.Record.InstalledAt.UTC().UnixMicro()
	return modapi.InstallationIdentity{
		DataOwnerRef:         ownerRef,
		DataInstallationRef:  dataInstallationRef,
		InstallationScope:    db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt),
		QuickInstallation:    quickInstallation(p),
		DeviceInstallationID: modapi.DeviceInstallationID(deviceRelayInstallationID(deviceRelayManagerID(managerID), p.Record.StorageKey(), generation)),
	}
}

// moduleCallAllowed gates the formal write surfaces of a configured ownership-protected module. Extensions without a
// policy keep their ordinary behavior. In LEGACY the host policy decides whether local development packages remain
// ordinary; FROZEN and unknown states deny every runtime. CLAIMED admits only the exact enabled active target and, for
// guest callbacks, the process that owns the invocation.
func (h *Manager) moduleCallAllowed(ctx context.Context, p *extension.Extension, guestRun bool) bool {
	if h == nil {
		return false
	}
	if p == nil {
		return true
	}
	policy := h.claimedModuleFor(p.Record.ID)
	if policy == nil {
		return true
	}
	if !h.modules().On(string(policy.Contract().ID)) {
		return false
	}
	authority, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return false
	}
	contract := policy.Contract()
	if authority.State == modapi.ModuleOwnershipLegacy {
		// A locally built development/test package has no market origin and may retain ordinary extension behavior.
		// Any market-origin package is a possible takeover target and stays isolated until an explicit claim,
		// including when the current market cannot be read; provenance failure must not fail open.
		return contract.AllowUnclaimedDevelopment && p.Record.Origin == "" && p.Record.MarketKey == ""
	}
	if authority.State != modapi.ModuleOwnershipClaimed {
		return false
	}
	status, err := h.moduleProviderStatus(ctx, policy)
	if err != nil || !status.Writes() || status.Provider == nil || status.Provider.StorageKey != p.Record.StorageKey() {
		return false
	}
	if !guestRun {
		return true
	}
	runtime := h.extensions.runtimeAt(p.Record.ID)
	return runtime != nil && runtime.proc != nil && runtime.proc.OwnsInvocation(ctx)
}

func (h *Manager) restoreOffer(ctx context.Context, p *extension.Extension, ownership modapi.ModuleOwnership) (storageRestoreRequest, error) {
	if !moduleslot.MatchesPackage(p, h.installedOfficialPackage(ctx, p.Record), ownership.Target, h.opts.ClaimedModule.Contract()) ||
		p.Record.Version == "" || p.Record.PackageDigest == "" || p.Record.InstalledAt.UnixMicro() <= 0 {
		return storageRestoreRequest{}, i18n.Err("extension-storage.restore_unverified")
	}
	source, id := moduleslot.RestoreRequest(h.opts.ManagerID, p, ownership)
	return storageRestoreRequest{Source: source, RequestID: id}, nil
}

func (h *Manager) authorizeRestore(ctx context.Context, p *extension.Extension, scope *extension.StorageScope, in storageRestoreRequest, actor string) error {
	policy := h.claimedModuleFor(p.Record.ID)
	if policy == nil {
		return nil
	}
	ownership, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return i18n.Err("extension-storage.unavailable")
	}
	switch ownership.State {
	case modapi.ModuleOwnershipLegacy:
		return nil
	case modapi.ModuleOwnershipClaimed:
		offer, err := h.restoreOffer(ctx, p, ownership)
		if err != nil {
			return err
		}
		if in != offer {
			return i18n.Err("extension-storage.restore_changed")
		}
		scope.AuthorizeRestore(ownership.Epoch, ownership.Target.InstallationGeneration, p.Record, actor)
		return nil
	default:
		return i18n.Err("extension-status.takeover_unfinished")
	}
}

func (h *Manager) claimRestoreStatus(ctx context.Context, p *extension.Extension, ownership modapi.ModuleOwnership) (storageRestoreRequest, error) {
	offer, err := h.restoreOffer(ctx, p, ownership)
	if err != nil {
		return storageRestoreRequest{}, err
	}
	spaces, ok := h.opts.Store.(interface {
		ClaimedStorageAvailable(context.Context, string, extension.Record) (bool, error)
	})
	if !ok {
		return storageRestoreRequest{}, i18n.Err("extension-storage.unavailable")
	}
	found, err := spaces.ClaimedStorageAvailable(ctx, offer.Source, p.Record)
	if err != nil {
		return storageRestoreRequest{}, i18n.Err("extension-storage.unavailable")
	}
	if !found {
		return storageRestoreRequest{}, i18n.Err("extension-storage.restore_missing")
	}
	return offer, nil
}
