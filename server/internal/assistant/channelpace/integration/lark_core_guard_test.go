package integration

import (
	"testing"

	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// skipWithoutLarkModule guards the Feishu-specific cases in persona_core_only builds, where the lark module is
// compiled out and the channel port is larkhost.None. The cases run in the normal build.
func skipWithoutLarkModule(t *testing.T) {
	t.Helper()
	if !larkhost.InBuild(moduleswitch.Set{}) {
		t.Skip("lark module is not in this build")
	}
}
