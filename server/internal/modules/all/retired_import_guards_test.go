//go:build !persona_core_only && persona_without_weekly_review && persona_without_cache_monitor

package all

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

func loadOneImport(t *testing.T, d *db.DB, dir, id string) {
	t.Helper()
	r := importRegistry(t, d, dir)
	holdRetiredDefaults(r)
	importer := r.Bootstraps[id]
	if importer == nil {
		t.Fatalf("missing non-empty bootstrap importer for %s", id)
	}
	r.Bootstraps = map[string]extension.BuiltinBootstrap{id: importer}
	mustImport(t, r.Load(t.Context()))
}

func TestRetiredImportUninstall(t *testing.T) {
	for _, id := range []string{reviews.WeeklyID, cacheID} {
		for _, mode := range []string{"retained", "cleared", "legacy retention", "purge all", "purge generation"} {
			t.Run(id+"/"+mode, func(t *testing.T) {
				ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
				seedRelease(t, d, "v0.17.0")
				mustImport(t, d.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{cacheID}}))
				manifest, _ := extension.RetiredBuiltinManifest(id)
				row := retiredMarketRow(id, manifest)
				mustImport(t, d.PutExtension(ctx, row))
				keep := mode != "cleared"
				mustImport(t, d.DeleteExtensionRecordRetainingData(ctx, row, keep))
				if mode == "legacy retention" {
					importSQL(t, d, "DELETE FROM settings WHERE key=$1", "migrations.builtin_stop_shell."+id)
				}
				purge := mode == "purge all" || mode == "purge generation"
				if purge {
					var old, got json.RawMessage
					_, err := d.Setting(ctx, weeklyRecord, &old)
					mustImport(t, err)
					purgeRetiredData(t, d, dir, row, mode == "purge generation")
					found, err := d.Setting(ctx, weeklyRecord, &got)
					mustImport(t, err)
					if !found || !bytes.Equal(old, got) {
						t.Fatal("purge consumed the original review")
					}
					keep = false
				}
				if exists, err := d.RetainedSlotExists(ctx, id); err != nil || exists != keep {
					t.Fatal("wrong retained slot")
				}
				before := importSnapshot(t, d)
				for range 2 {
					loadOneImport(t, d, dir, id)
					if importSnapshot(t, d) != before {
						t.Fatal("uninstall restored a slot or consumed legacy settings")
					}
				}
				if retiredStopShell(t, d, id) == keep {
					t.Fatal("wrong stop-shell receipt for independent installation")
				}
				if purge {
					row = retiredMarketRow(id, manifest)
					mustImport(t, d.PutExtension(ctx, row))
					r := restartImport(t, d, dir)
					p := r.SnapshotExact(id)
					if p == nil || p.Record.Source != extension.SourceInstalled || !p.Record.Enabled || !p.Record.InstalledAt.Equal(row.InstalledAt) {
						t.Fatal("purge prevented a fresh market installation")
					}
				}
			})
		}
	}
}

// A market rename changes the public ID but keeps the original storage key.
// After uninstall either name can still reserve an import slot.
func TestRetiredPurgeRenamed(t *testing.T) {
	const other = "renamed-package"
	for _, tc := range []struct {
		name, slot, public string
		keepSlot           bool
	}{
		{"storage only", reviews.WeeklyID, other, false},
		{"public only", other, reviews.WeeklyID, false},
		{"both", reviews.WeeklyID, cacheID, false},
		{"storage retained", reviews.WeeklyID, cacheID, true},
	} {
		for _, mode := range []string{"all", "generation"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
				seedRelease(t, d, "v0.17.0")
				if tc.public == cacheID {
					mustImport(t, d.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{cacheID}}))
				}
				row := retainMarketForPurge(t, d, tc.slot, tc.public)
				if tc.keepSlot {
					importSQL(t, d, `INSERT INTO extension_retained_settings(storage_id,extension_key,installed_at,provider,version,config)
						VALUES ('other-storage',$1,now(),'fixture','1.0.0','{}')`, tc.slot)
				}
				purgeRetiredData(t, d, dir, row, mode == "generation")
				held, err := d.RetainedSlotExists(ctx, tc.slot)
				mustImport(t, err)
				if held != tc.keepSlot {
					t.Fatalf("storage ID %s: retained=%v", tc.slot, held)
				}
				before := importSnapshot(t, d)
				for start := range 2 {
					r := importRegistry(t, d, dir)
					holdRetiredDefaults(r)
					mustImport(t, r.Load(ctx))
					if importSnapshot(t, d) != before {
						t.Fatalf("start %d restored a renamed slot or changed legacy data", start+1)
					}
				}
				if got := retiredStopShell(t, d, tc.slot); got != (tc.slot != other && !tc.keepSlot) {
					t.Fatalf("storage ID %s: unexpected stop receipt %t", tc.slot, got)
				}
				if got := retiredStopShell(t, d, tc.public); got != (tc.public != other) {
					t.Fatalf("public ID %s: unexpected stop receipt %t", tc.public, got)
				}
			})
		}
	}
}

func TestRetiredImportExistingBuiltin(t *testing.T) {
	for _, id := range []string{reviews.WeeklyID, cacheID} {
		t.Run(id, func(t *testing.T) {
			ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
			if id == reviews.WeeklyID {
				seedRelease(t, d, "v0.17.0")
			}
			mustImport(t, d.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Disabled: []string{id}}))
			row := legacyCacheRow()
			if id == reviews.WeeklyID {
				row = retiredMarketRow(id, retiredWeeklyReviewManifest)
				row.Source, row.Origin = extension.SourceBuiltin, ""
			}
			mustImport(t, d.PutExtension(ctx, row))
			before := importSnapshot(t, d)
			loadOneImport(t, d, dir, id)
			if id == reviews.WeeklyID {
				if importSnapshot(t, d) != before {
					t.Fatal("existing row consumed unimported weekly data")
				}
				return
			}
			var corrected bool
			mustImport(t, d.QueryRow(ctx, `SELECT NOT enabled AND disabled_contributions ? 'ui/summary' AND installed_at=$2 FROM plugins WHERE id=$1`, id, row.InstalledAt).Scan(&corrected))
			if !corrected {
				t.Fatal("stale enabled cache row survived the owner's disable")
			}
		})
	}
}

func TestRetiredImportCacheChoice(t *testing.T) {
	for _, on := range []bool{true, false} {
		d := retiredUninstallDB(t)
		sw := db.ModuleSwitch{Disabled: []string{cacheID}}
		if on {
			sw = db.ModuleSwitch{Enabled: []string{cacheID}}
		}
		mustImport(t, d.PutSetting(t.Context(), db.ModulesSettingKey, sw))
		r := restartImport(t, d, t.TempDir())
		if p := r.Orphan(cacheID); p == nil || p.Record.Enabled != on {
			t.Fatalf("lost explicit cache choice %t", on)
		}
		var saved db.ModuleSwitch
		_, err := d.Setting(t.Context(), db.ModulesSettingKey, &saved)
		mustImport(t, err)
		if slices.Contains(saved.Enabled, cacheID) {
			t.Fatal("old producer still enabled")
		}
	}
}

// An older data space can outlive the settings for its generation. Only the
// deletion that releases the last settings reservation should stop the import.
func TestRetiredPurgeBoundaries(t *testing.T) {
	const id = reviews.WeeklyID
	manifest, _ := extension.RetiredBuiltinManifest(id)
	move := func(string) error { return nil }
	for _, tc := range []string{"empty", "reinstall", "occupied", "generations", "another slot", "rollback"} {
		t.Run(tc, func(t *testing.T) {
			ctx, d := t.Context(), retiredUninstallDB(t)
			row := retiredMarketRow(id, manifest)
			scope := extension.StorageScope{Owner: true, PublicID: id, InstalledAt: row.InstalledAt}
			if tc != "empty" {
				mustImport(t, d.PutExtension(ctx, row))
				if tc == "generations" {
					importSQL(t, d, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state)
						VALUES('older-retained-space-id',$1,$1,$2,'{}')`, id, row.InstalledAt)
				}
				mustImport(t, d.DeleteExtensionRecordRetainingData(ctx, row, true))
			}
			switch tc {
			case "empty":
				ok, err := d.PurgeExtensionRetention(ctx, id, nil, move)
				mustImport(t, err)
				if ok {
					t.Fatal("purged missing retention")
				}
				ok, err = d.PurgeRetainedSpace(ctx, scope, "settings", move)
				mustImport(t, err)
				if ok {
					t.Fatal("purged missing generation")
				}
			case "reinstall":
				ok, err := d.PurgeExtensionRetention(ctx, id, []extension.Record{retiredMarketRow(id, manifest)}, move)
				mustImport(t, err)
				if !ok || countPlugins(t, d, id) != 1 {
					t.Fatal("missing simultaneous reinstall")
				}
			case "occupied":
				live := retiredMarketRow(id, manifest)
				live.Source, live.Origin = extension.SourceBuiltin, ""
				mustImport(t, d.PutExtension(ctx, live))
				ok, err := d.PurgeRetainedSpace(ctx, scope, "settings", move)
				mustImport(t, err)
				if !ok || countPlugins(t, d, id) != 1 {
					t.Fatal("changed the active installation")
				}
			case "generations":
				next := retiredMarketRow(id, manifest)
				next.ExpectedRetention = row.InstalledAt
				mustImport(t, d.PutExtension(ctx, next))
				mustImport(t, d.DeleteExtensionRecordRetainingData(ctx, next, true))
				ok, err := d.PurgeRetainedSpace(ctx, scope, "older-retained-space-id", move)
				mustImport(t, err)
				if !ok || retiredStopShell(t, d, id) {
					t.Fatal("stopped the slot before its last retained generation")
				}
				scope.InstalledAt = next.InstalledAt
				ok, err = d.PurgeRetainedSpace(ctx, scope, "settings", move)
				mustImport(t, err)
				if !ok || !retiredStopShell(t, d, id) {
					t.Fatal("missing receipt for the last retained generation")
				}
				return
			case "another slot":
				importSQL(t, d, `UPDATE extension_retained_settings SET storage_id=$2 WHERE extension_key=$1`, id, cacheID)
				importSQL(t, d, `INSERT INTO extension_retained_settings(storage_id,extension_key,installed_at,provider,version,config)
					VALUES ($1,'other-name',now(),'fixture','1.0.0','{}')`, id)
				ok, err := d.PurgeRetainedSpace(ctx, scope, "settings", move)
				mustImport(t, err)
				if !ok || !retiredStopShell(t, d, cacheID) {
					t.Fatal("missing receipt for the released storage ID")
				}
			case "rollback":
				fail := errors.New("move failed")
				_, err := d.PurgeExtensionRetention(ctx, id, nil, func(string) error { return fail })
				if !errors.Is(err, fail) {
					t.Fatal(err)
				}
				if exists, err := d.RetainedSlotExists(ctx, id); err != nil || !exists {
					t.Fatal("failed purge lost retained settings")
				}
			}
			if retiredStopShell(t, d, id) {
				t.Fatal("unexpected purge receipt")
			}
		})
	}
}
