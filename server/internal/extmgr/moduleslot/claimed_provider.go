package moduleslot

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// DeclaredProvider returns the module provider for a host-declared extension module id, if any.
func DeclaredProvider(id string) assistantwire.IntegrationModuleProvider {
	for _, m := range modapi.ExtensionModules() {
		if string(m.ID) == id {
			return assistantwire.IntegrationModuleProvider{Module: assistantwire.CapabilityModuleID(m.ID)}
		}
	}
	return assistantwire.IntegrationModuleProvider{}
}

// HotAliasProvider projects a verified built-in module alias onto its catalog provider and availability.
// An enabled alias whose runtime is not yet ready reports not_connected instead of available.
func HotAliasProvider(
	id string,
	recordEnabled, active bool,
	availability assistantwire.IntegrationAvailability,
) (assistantwire.IntegrationModuleProvider, assistantwire.IntegrationAvailability) {
	provider := assistantwire.IntegrationModuleProvider{
		Module:   assistantwire.CapabilityModuleID(id),
		Official: true,
		Loaded:   active,
		HotAlias: true,
	}
	if recordEnabled && !active && availability.State == assistantwire.IntegrationStateAvailable {
		availability = assistantwire.IntegrationAvailability{
			State:  assistantwire.IntegrationStateUnavailable,
			Reason: assistantwire.IntegrationReasonNotConnected,
		}
	}
	return provider, availability
}

// ClaimedProvider projects a verified claimed installation onto its catalog provider and availability.
// Only an exact CLAIMED target matching storage key and installation generation claims the module slot.
func ClaimedProvider(
	id, storageKey string,
	installedAt time.Time,
	recordEnabled, moduleOn bool,
	status modapi.InstallationProviderStatus,
	availability assistantwire.IntegrationAvailability,
) (assistantwire.IntegrationModuleProvider, assistantwire.IntegrationAvailability, bool) {
	if status.Authority != modapi.ModuleOwnershipClaimed || !status.Matched || status.Provider == nil ||
		status.Provider.StorageKey != storageKey ||
		status.Provider.InstallationGeneration != installedAt.UTC().UnixMicro() {
		return assistantwire.IntegrationModuleProvider{}, availability, false
	}
	provider := assistantwire.IntegrationModuleProvider{
		Module:   assistantwire.CapabilityModuleID(id),
		Official: true,
		Loaded:   moduleOn && recordEnabled && status.Writes(),
	}
	switch {
	case !moduleOn:
		availability = assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateModuleOff}
	case !recordEnabled:
		// summaryView maps disabled records to IntegrationStateDisabled; keep it if already set.
		if availability.State == assistantwire.IntegrationStateAvailable {
			availability = assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}
		}
	case !status.Enabled:
		if availability.State == assistantwire.IntegrationStateAvailable {
			availability = assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}
		}
	case !status.Active:
		if availability.State == assistantwire.IntegrationStateAvailable {
			availability = assistantwire.IntegrationAvailability{
				State:  assistantwire.IntegrationStateUnavailable,
				Reason: assistantwire.IntegrationReasonNotConnected,
			}
		}
	}
	return provider, availability, true
}
