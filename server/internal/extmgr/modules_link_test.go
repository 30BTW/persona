package extmgr_test

// Link built-in modules from the external test package as the manager does (docs/architecture/core-and-modules.md
// "Guards"), so persona_without_<id> tags that leave extmgr's own file set unchanged reuse its compiled package.
import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/schedule/integration"
	"github.com/nwverse/persona/server/internal/extmgr"
	_ "github.com/nwverse/persona/server/internal/modules/all"
)

func TestCallerRolesEndToEnd(t *testing.T) {
	extmgr.CheckCallerRoleWrites(t, func(t *testing.T, h *extmgr.Manager) {
		integration.CallOwnerConnector(t, h, "ext_update", `{"text":"private sample"}`)
	})
}
