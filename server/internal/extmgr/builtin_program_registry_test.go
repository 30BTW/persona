package extmgr

// Test-only ownership table for the built-in program→module registry. The production composition root
// (internal/modules/all/computeruse.go) registers these same pairings into builtinext when the module is built;
// extmgr's white-box test binary does not always link that root (and the trim-tag lanes compile the composition file
// out), so register the canonical pairings here to test the generic filtering and gating mechanism itself.

import "github.com/nwverse/persona/server/internal/builtinext"

const testComputerUseModule = "computer-use"

func init() {
	builtinext.RegisterBuiltinProgramModule(egoExtensionID, testComputerUseModule)
	builtinext.RegisterBuiltinProgramModule(cuaExtensionID, testComputerUseModule)
}
