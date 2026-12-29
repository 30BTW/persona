package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// requireBuiltinModules skips plugin-lifecycle cases in builds that leave these optional modules out
// (persona_core_only). They are provided either as modapi modules (modules/all) or standard extensions
// (builtinext); the normal build compiles both sets in.
func requireBuiltinModules(t *testing.T, ids ...string) {
	t.Helper()
	present := make(map[string]bool)
	for _, module := range all.Builtin() {
		present[module.Info().ID] = true
	}
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		present[desc.Module] = true
	}
	for _, id := range ids {
		if !present[id] {
			t.Skipf("optional module %q is not in this build", id)
		}
	}
}
