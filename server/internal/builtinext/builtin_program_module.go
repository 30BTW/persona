package builtinext

// builtin_program_module.go is the generic registry mapping a built-in node program id (the ids advertised in a
// node's node.info.builtin_programs, e.g. "cua" and "ego") to the optional server module that provides it.
//
// Core's extension manager (internal/extmgr) reads this registry to switch-filter programs in node.info and to gate
// the per-program surfaces and tools. Module composition roots (internal/modules/all) populate it from init through
// RegisterBuiltinProgramModule, exactly as they populate the program and standard-extension registries above.
//
// It lives in this neutral package rather than in internal/extmgr so the composition root can register without
// importing extmgr. That edge would reverse package initialization in extmgr's re-executed connector fixture: the
// fixture child runs its registration init from the extmgr test package, which would then initialize before
// modules/all and therefore before the GitHub program was registered.
//
// The "iphone" -> "phone-extra" and "imessage" -> "imessage" pairings predate this seam and remain defaults until
// their own composition roots move onto RegisterBuiltinProgramModule; their behavior is unchanged.

import "sync"

var (
	builtinProgramModuleMu sync.RWMutex
	builtinProgramModules  = map[string]string{
		"iphone":   "phone-extra",
		"imessage": "imessage",
	}
)

// RegisterBuiltinProgramModule records that the built-in node program programID is provided by moduleID. Composition
// roots call it from init; the same pairing may be registered more than once (the test binary links both the
// composition root and a test harness). A conflicting owner is a wiring bug and panics.
func RegisterBuiltinProgramModule(programID, moduleID string) {
	builtinProgramModuleMu.Lock()
	defer builtinProgramModuleMu.Unlock()
	if old, ok := builtinProgramModules[programID]; ok && old != moduleID {
		panic("builtinext: built-in program " + programID + " is owned by both modules " + old + " and " + moduleID)
	}
	builtinProgramModules[programID] = moduleID
}

// BuiltinProgramModule returns the module owning programID and whether one is registered.
func BuiltinProgramModule(programID string) (string, bool) {
	builtinProgramModuleMu.RLock()
	defer builtinProgramModuleMu.RUnlock()
	m, ok := builtinProgramModules[programID]
	return m, ok
}
