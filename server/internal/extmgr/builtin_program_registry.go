package extmgr

// builtin_program_registry.go is the Core side of the generic seam between built-in node programs and the optional
// modules that provide them. The programID -> moduleID ownership table itself lives in the neutral builtinext
// package (builtinext.RegisterBuiltinProgramModule / BuiltinProgramModule) so module composition roots can register
// without importing extmgr; extmgr only reads it here. Core never names a concrete feature module id beyond the two
// legacy defaults held by builtinext (extmgr/AGENTS.md "Must Not": never add extension-specific glue to Core).
//
// switchedInfo uses builtinProgramModule to filter switched-off modules from node.info, and the per-node surface
// gates (browser.go / computer.go) use the Manager methods below.

import (
	"slices"

	"github.com/nwverse/persona/server/internal/builtinext"
)

// builtinProgramModule returns the module owning programID and whether one is registered.
func builtinProgramModule(programID string) (string, bool) {
	return builtinext.BuiltinProgramModule(programID)
}

// programModuleOn reports whether the module owning programID is on in the hub's current switch set. A program with
// no registered owner is core-provided and is not switch-gated through this seam.
func (h *Manager) programModuleOn(programID string) bool {
	mod, ok := builtinProgramModule(programID)
	if !ok {
		return true
	}
	return h.modules().On(mod)
}

// nodeAdvertisesBuiltin reports whether m's node.info announces programID in builtin_programs. A node from before the
// field existed sends an empty list; that legacy path is kept (the call's own unknown-method answer handles
// availability), so an empty list means "unknown", never "absent". A non-empty list is authoritative: a trimmed node
// (persona_core_only / persona_without_computer_use) omits the programs its build lacks even when the hub is full and
// its own switch is on.
func (h *Manager) nodeAdvertisesBuiltin(m *Machine, programID string) bool {
	m.mu.Lock()
	programs := m.info.BuiltinPrograms
	m.mu.Unlock()
	if len(programs) == 0 {
		return true
	}
	return slices.Contains(programs, programID)
}

// builtinProgramAvailableOnConfigured reports whether one of the configured machine ids is a Mac that advertises
// programID (or is a legacy node with no program list). The assistant tool surface is hub-global, so one capable Mac
// keeps the tools; a configured machine not currently known gives no evidence it lacks the program and is treated as
// available. Only a known Mac whose non-empty list omits the program counts as trimmed.
func (h *Manager) builtinProgramAvailableOnConfigured(programID string, machineIDs []string) bool {
	for _, id := range machineIDs {
		m := h.machineByID(id)
		if m == nil {
			continue
		}
		m.mu.Lock()
		goos, programs := m.info.OS, m.info.BuiltinPrograms
		m.mu.Unlock()
		if goos != "darwin" {
			continue
		}
		if len(programs) == 0 || slices.Contains(programs, programID) {
			return true
		}
	}
	return false
}
