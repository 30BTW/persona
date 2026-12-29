//go:build !persona_core_only && persona_without_briefing && persona_without_knowledge_history && persona_without_second_opinion && persona_without_web_publishing

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

// The old managers wrote these settings in empty databases. Keep the import
// slots out of this test so their claims cannot freeze the history for us.
func TestRetiredDefaultOnUpgrade(t *testing.T) {
	for _, version := range []string{"v0.10.1", "v0.17.0", "v0.28.0", "fresh"} {
		t.Run(version, func(t *testing.T) {
			ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
			seedDefaultRelease(t, d, version)
			before := importSnapshot(t, d)
			for start := range 3 {
				r := importRegistry(t, d, dir)
				r.Bootstraps = nil
				mustImport(t, r.Load(ctx))
				for _, id := range retiredDefaults {
					p := r.Orphan(id)
					if version == "fresh" {
						if p != nil {
							t.Fatalf("start %d installed %s", start, id)
						}
					} else if p == nil || !p.Record.Enabled {
						t.Fatalf("start %d lost the enabled %s installation", start, id)
					}
				}
				if (version == "fresh" || start > 0) && importSnapshot(t, d) != before {
					t.Fatal("fresh start or restart changed stored state")
				}
				// loadSandboxes runs after registry load. It freezes the old
				// decision before it creates the sandbox on a new server.
				if start == 0 && version == "fresh" {
					mustImport(t, d.FreezeBuiltinPriorManager(ctx))
					mustImport(t, d.PutSetting(ctx, "extension_sandbox", map[string]bool{"seeded": true}))
				}
				var prior bool
				ok, err := d.Setting(ctx, db.BuiltinPriorManagerKey, &prior)
				mustImport(t, err)
				if !ok || prior != (version == "v0.10.1" || version == "v0.17.0") {
					t.Fatalf("start %d prior manager found=%t value=%t", start, ok, prior)
				}
				before = importSnapshot(t, d)
			}
		})
	}
}

// These packages must retain access to their predecessor's reviews and pages.
func TestRetiredDefaultOnAdoption(t *testing.T) {
	for _, id := range []string{"second-opinion", "web-publishing"} {
		t.Run(id, func(t *testing.T) {
			market, record, entry := signedRetiredMarket(t, id)
			for _, version := range []string{"v0.10.1", "v0.17.0", "v0.28.0"} {
				t.Run(version, func(t *testing.T) {
					ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
					seedDefaultRelease(t, d, version)
					mustImport(t, d.PutExtensionMarket(ctx, record))
					r := restartImport(t, d, dir)
					orphan := r.Orphan(id)
					if orphan == nil || !orphan.Record.Enabled {
						t.Fatal("missing enabled predecessor")
					}
					pv, err := r.PreviewMarket(ctx, market, record.ID, entry, "")
					mustImport(t, err)
					p, err := r.AutoAdoptPlan(ctx, pv.ID, pv.Digest, "automatic")
					mustImport(t, err)
					if !p.Record.VerifiedLegacyDataOwner() || !p.Record.InstalledAt.Equal(orphan.Record.InstalledAt) {
						t.Fatal("automatic adoption lost the predecessor's data identity")
					}
					before := importSnapshot(t, d)
					restartImport(t, d, dir)
					if importSnapshot(t, d) != before {
						t.Fatal("restart overwrote the successor")
					}
				})
			}
		})
	}
}

// Saved disables without a receipt still belong to the owner. With a
// receipt, only the child fence is obsolete, never the parent switch.
func TestRetiredDefaultOnOwnerChoices(t *testing.T) {
	for _, tc := range []string{"owner", "parent", "uninstalled", "occupied", "disabled row", "retained", "unreadable"} {
		t.Run(tc, func(t *testing.T) {
			ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
			mustImport(t, d.PutSetting(ctx, db.BuiltinPriorManagerKey, true))
			for _, id := range retiredDefaults {
				switch tc {
				case "uninstalled":
					mustImport(t, d.PutSetting(ctx, "migrations.builtin_stop_shell."+id, true))
				case "occupied", "disabled row", "retained":
					m, _ := extension.RetiredBuiltinManifest(id)
					row := retiredMarketRow(id, m)
					if tc == "disabled row" {
						row.Source, row.Origin, row.Enabled = extension.SourceBuiltin, "", false
					}
					mustImport(t, d.PutExtension(ctx, row))
					if tc == "retained" {
						mustImport(t, d.DeleteExtensionRecordRetainingData(ctx, row, true))
						importSQL(t, d, "DELETE FROM settings WHERE key=$1", "migrations.builtin_stop_shell."+id)
					}
				}
			}
			switch tc {
			case "owner":
				mustImport(t, d.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Disabled: retiredDefaults}))
			case "parent":
				seedDefaultRelease(t, d, "v0.28.0")
				mustImport(t, d.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Disabled: append([]string{"knowledge-ui"}, retiredDefaults...)}))
			case "unreadable":
				mustImport(t, d.PutSetting(ctx, db.BuiltinPriorManagerKey, "unreadable"))
			}
			before := importSnapshot(t, d)
			load := func() {
				r := importRegistry(t, d, dir)
				r.Bootstraps = nil
				mustImport(t, r.Load(ctx))
			}
			load()
			if tc == "parent" {
				for _, id := range retiredDefaults {
					if (countPlugins(t, d, id) == 1) != (id != "knowledge-history") {
						t.Fatalf("wrong parent decision for %s", id)
					}
				}
			} else if importSnapshot(t, d) != before {
				t.Fatal("backfill ignored an owner choice, slot or read error")
			}
			if tc == "unreadable" {
				mustImport(t, d.PutSetting(ctx, db.BuiltinPriorManagerKey, true))
				load()
				for _, id := range retiredDefaults {
					if countPlugins(t, d, id) != 1 {
						t.Fatalf("missing %s on retry", id)
					}
				}
			}
		})
	}
}
