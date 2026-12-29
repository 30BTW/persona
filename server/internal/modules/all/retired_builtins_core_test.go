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
	for _, id := range retiredDefaults {
		proofs, _ := extension.RetiredBuiltinEvidence(id)
		if len(proofs) != 1 || proofs[0].Kind() != extension.RetiredEvidenceDefaultOnReceipt {
			t.Errorf("Core must require a receipt for %s", id)
		}
	}
	for _, version := range []string{"core", "full", "v0.28.0"} {
		t.Run(version, func(t *testing.T) {
			d, dir := retiredUninstallDB(t), t.TempDir()
			switch version {
			case "v0.28.0":
				seedDefaultRelease(t, d, version)
			case "core":
				mustImport(t, d.PutSetting(t.Context(), "extension_sandbox", map[string]bool{"seeded": true}))
			case "full":
				seedRelease(t, d, "v0.17.0")
				mustImport(t, d.PutSetting(t.Context(), "modules", map[string][]string{"enabled": {"cache-monitor"}}))
			}
			before := importSnapshot(t, d)
			for start := range 3 {
				restartImport(t, d, dir)
				rows, err := d.Extensions(t.Context())
				mustImport(t, err)
				t.Logf("Core start %d: %d plugin rows", start+1, len(rows))
				if len(rows) != 0 {
					t.Fatalf("Core start %d wrote %d rows, want 0", start+1, len(rows))
				}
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
