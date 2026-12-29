// Package computeruse is the manager-side face of the computer-use module: the built-in ego browser program and the
// computer peripheral drivers that run on a node. Its implementation lives in computer-use/nodebrowser and is wired to
// the node core by the node composition root (internal/modules/all/node) through internal/node/computerport; this
// package only carries the manifest so the manager's module list can announce it. The node-side behavior is
// registered from internal/modules/all/node, not here.
//
//persona:layer library
package computeruse

import (
	"embed"
	"encoding/json"
	"io/fs"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

//go:embed programs
var programs embed.FS

// Programs define the built-in programs that operate the computer (cua) and the browser (ego), a directory for each:
// what the manager lists it as, its settings form, and both in the other languages
// (builtinext.RegisterBuiltinProgramModulePresent). The manager stores the settings, under the program's id.
func Programs() fs.FS {
	sub, err := fs.Sub(programs, "programs")
	if err != nil {
		panic("computer-use: programs: " + err.Error()) // embedded: never at run time
	}
	return sub
}

// Module is the computer-use module's manager side.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("computer-use: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds nothing on the manager: the module's program runs on the computers
// (internal/modules/all/node), where the browser bridge follows the build and runtime switches.
func (Module) Register(modapi.Host) error { return nil }
