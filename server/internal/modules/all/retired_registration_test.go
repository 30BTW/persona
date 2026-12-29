//go:build !persona_core_only && !persona_without_weekly_review && !persona_without_cache_monitor && !persona_without_briefing

package all

import (
	"github.com/nwverse/persona/server/internal/db"
	"testing"
)

// The program table is populated at build time. If registration failed,
// neither the importer nor the missing-row backfill may take its place.
func TestRetiredRegistrationFailure(t *testing.T) {
	d := retiredUninstallDB(t)
	seedRelease(t, d, "v0.17.0")
	mustImport(t, d.PutSetting(t.Context(), db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{cacheID}}))
	mustImport(t, d.PutSetting(t.Context(), "migrations.default_on_builtin.briefing", true))
	before := importSnapshot(t, d)
	restartImport(t, d, t.TempDir())
	if importSnapshot(t, d) != before {
		t.Fatal("a compiled program was treated as retired after registration failed")
	}
}
