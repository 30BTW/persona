//go:build !persona_without_engines_extra && !persona_core_only

package node

import (
	"github.com/nwverse/persona/server/internal/modules/engines-extra/rexhost"
	"github.com/nwverse/persona/server/internal/modules/engines-extra/ternhost"
	"github.com/nwverse/persona/server/internal/node/engineport"
)

// The extra terminal engines module (Tern, Rex) on the node.
func init() {
	engineport.Provide("engines-extra", ternhost.Driver{}, rexhost.Driver{})
}
