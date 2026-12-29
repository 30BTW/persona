//go:build persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestRetiredBuiltinsAreAbsentInCoreOnly proves the "build without the
// built-ins" shape the backfill targets: the frozen list still ships as data,
// while no compiled standard extension provides those ids, so the registry
// classifies the restored row as an orphan rather than a live built-in.
func TestRetiredBuiltinsAreAbsentInCoreOnly(t *testing.T) {
	active := map[string]bool{}
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		active[desc.Subcommand] = true
	}
	for _, id := range extension.RetiredBuiltinIDs() {
		if _, ok := builtinext.LookupProgram(id); ok {
			t.Fatalf("%s is compiled in a core-only build", id)
		}
		if active[id] {
			t.Fatalf("%s is registered as an active standard extension in core-only", id)
		}
	}
}

// Before v0.18 a Core manager seeded its sandbox too. A switch from Full
// to Core must also leave any unclaimed legacy settings for a Full build.
func TestRetiredCoreLeavesImportsAlone(t *testing.T) {
	for _, version := range []string{"core", "full"} {
		t.Run(version, func(t *testing.T) {
			d, dir := retiredUninstallDB(t), t.TempDir()
			if version == "core" {
				mustImport(t, d.PutSetting(t.Context(), "extension_sandbox", map[string]bool{"seeded": true}))
			} else {
				seedRelease(t, d, "v0.17.0")
				mustImport(t, d.PutSetting(t.Context(), "modules", map[string][]string{"enabled": {"cache-monitor"}}))
			}
			before := importSnapshot(t, d)
			for range 3 {
				restartImport(t, d, dir)
				if importSnapshot(t, d) != before {
					t.Fatal("Core changed a legacy setting, receipt or installation")
				}
			}
		})
	}
	for _, id := range []string{"weekly-review", "cache-monitor"} {
		if _, listed := extension.RetiredBuiltinManifest(id); listed {
			t.Fatalf("Core registered the %s importer", id)
		}
	}
}
