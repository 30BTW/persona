package all

import (
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// A marketplace installation can outlive the built-in program and its switch.
func init() {
	sandbox.RequireInstalled(knowledgeuihost.ModuleID)
}
