//go:build !persona_without_computer_use && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/builtinext"
	computeruse "github.com/nwverse/persona/server/internal/modules/computer-use"
)

// The computer-use module: the ego browser program and the computer peripherals run on the computers
// (internal/modules/all/node); the manager's list holds its manifest, so a hub announces module.computer-use and a
// connected node keeps the ego bridge on. A build with persona_without_computer_use or persona_core_only leaves the
// module out of both composition roots.
func init() {
	modules = append(modules, computeruse.Module{})
	// Tell Core which built-in node programs this module owns, through the generic registration seam rather than a
	// computer-use-specific case in Core (extmgr/AGENTS.md). The hub uses this to filter switched-off modules from
	// node.info and to gate the ego/cua surfaces. The registry lives in the neutral builtinext package so this
	// composition root does not import extmgr (that edge would reorder the manager's fixture child initialization).
	builtinext.RegisterBuiltinProgramModule("ego", "computer-use")
	builtinext.RegisterBuiltinProgramModule("cua", "computer-use")
}
