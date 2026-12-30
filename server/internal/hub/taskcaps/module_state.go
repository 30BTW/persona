package taskcaps

import (
	"slices"

	"github.com/nwverse/persona/server/internal/extwire"
)

// ModuleState is the default manager's live hello facts the module gates read: its connection state, capabilities,
// effective module features and whether it publishes the modules marker. Fields stay unexported for the library
// layer; construct it with NewModuleState.
type ModuleState struct {
	connected        bool
	capabilities     []string
	moduleFeatures   []string
	modulesAnnounced bool
}

// NewModuleState captures one hello read for gate evaluation.
func NewModuleState(connected bool, capabilities, moduleFeatures []string, modulesAnnounced bool) ModuleState {
	return ModuleState{
		connected:        connected,
		capabilities:     capabilities,
		moduleFeatures:   moduleFeatures,
		modulesAnnounced: modulesAnnounced,
	}
}

// SwitchKnown reports whether the connected manager's hello is authoritative for module switches: it publishes the
// modules marker. Without the marker (an older manager) the handshake rule treats unpublished modules as on.
func (s ModuleState) SwitchKnown() bool { return s.connected && s.modulesAnnounced }

// SwitchAllowed reports whether the named module's switch capability or module.<id> flag is present.
func (s ModuleState) SwitchAllowed(moduleID, switchCapability string) bool {
	return ModuleSwitchAllowed(s.connected, s.capabilities, s.moduleFeatures, moduleID, switchCapability)
}

// Allowed evaluates a phone-tool policy against the hello. A policy without a module gate is always allowed.
func (s ModuleState) Allowed(policy PhoneToolPolicy) bool {
	if policy.module == "" && policy.switchCapability == "" {
		return true
	}
	return s.SwitchAllowed(policy.module, policy.switchCapability)
}

// ChoiceOff reports whether the capability's module is authoritatively off. It is the single module-switch rule
// shared by tool calls, pushes and operation receipts.
//
// Without the modules marker (or a disconnected manager) the handshake rule treats everything as on. When the hello
// already announces the capability or the module.<id> flag, it is on. For an extension-owned capability
// (extension=true, moduleID is the registry id) the approved report is authoritative: an explicit On=false drops
// the feature, while a missing report or a provider still loading is treated as on. A built-in capability with no
// extension registry entry follows the hello, which is authoritative once the marker is published.
func (s ModuleState) ChoiceOff(capability, moduleID string, extension bool, providers []extwire.ModuleProvider) bool {
	if !s.SwitchKnown() {
		return false
	}
	if s.SwitchAllowed(moduleID, capability) {
		return false
	}
	if extension {
		for _, provider := range providers {
			if string(provider.ID) == moduleID {
				return !provider.On
			}
		}
		// Report not arrived yet or the extension is still loading: never treat that as an explicit disablement.
		return false
	}
	return true
}

// ModulesAnnounced reports whether the hello features contain the modules marker.
func ModulesAnnounced(features []string) bool { return slices.Contains(features, ModulesMarker) }

// ModuleSwitchAllowed reports whether the live default manager announced the module's switch capability or its
// module.<id> flag. A missing hello (not connected) is never allowed: the phone-tool gates stay fail-closed.
func ModuleSwitchAllowed(connected bool, capabilities, moduleFeatures []string, moduleID, switchCapability string) bool {
	if !connected {
		return false
	}
	if switchCapability != "" && slices.Contains(capabilities, switchCapability) {
		return true
	}
	return moduleID != "" && slices.Contains(moduleFeatures, "module."+moduleID)
}
