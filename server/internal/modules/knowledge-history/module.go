// Package knowledgehistory is the knowledge history import's module, id knowledge-history
// (docs/architecture/core-and-modules.md "Knowledge history import", #14407, #16266): the import of the connectors'
// older chat history (kbhistory, the kb_history_* tools and its driver, docs/assistant/knowledge.md). The owner's
// consent plan, STOP record and provider checkpoint stay in the core. The driver uses the host's history
// decisions and chat listings through internal/kb. The knowledge pages' flag, module.knowledge-ui, is a
// client-only module's (modapi.ClientModules): switching it off switches this module off too (modapi.ImpliedOff).
// The memory itself, its files and search and the kb_* tools that read and write it, stays in the core, and so do
// the marks of the lines a knowledge base day shows that the owner sent from Persona (internal/assistant/kbsent,
// #16266).
//
// The core reaches it through internal/knowledgeuihost, filled by internal/modules/all; it reaches the core through
// its Host (layer.go) and the knowledge base (internal/kb), the remaining core-service dependency in
// archguard's testdata/module_services.txt.
package knowledgehistory

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the knowledge history import's module.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("knowledge-history: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds nothing: the kernel announces the module's feature flag (module.knowledge-history, its manifest's), and
// its tools, its loop's rounds and the selection page's chat lists reach the core through internal/knowledgeuihost,
// made per manager with the knowledge base's own schedule and route guard.
func (Module) Register(modapi.Host) error { return nil }
