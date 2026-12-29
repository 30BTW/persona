//go:build !persona_core_only && persona_without_weekly_review

package all

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"pgregory.net/rapid"
)

// Use the host's compiled command and grants for the reference run. The
// composition test pins the frozen bytes to the shipped manifest.
func addImportBuiltin(t *testing.T, r *extension.Registry, id string) {
	t.Helper()
	raw, ok := extension.RetiredBuiltinManifest(id)
	if !ok {
		t.Fatalf("missing frozen manifest for %s", id)
	}
	m, err := extension.Parse(raw)
	mustImport(t, err)
	m.Runtime.Command = extension.Command{Path: "personad"}
	m.Runtime.Args = []string{id}
	mustImport(t, r.AddStandardBuiltin(m, slices.Contains(retiredDefaults, id), nil))
	r.AllowBuiltinHandoff(id)
}

func TestRetiredImportMatchesCompiled(t *testing.T) {
	d, dir := retiredUninstallDB(t), t.TempDir()
	ctx := t.Context()
	due := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	defaultsRemoved := !slices.ContainsFunc(retiredDefaults, func(id string) bool {
		_, compiled := builtinext.LookupProgram(id)
		return compiled
	})
	core := retiredBuiltins()
	rapid.Check(t, func(rt *rapid.T) {
		seed := map[string]any{}
		booking := rapid.Bool().Draw(rt, "booking")
		rang := booking && rapid.Bool().Draw(rt, "rang")
		if rapid.Bool().Draw(rt, "review") || booking {
			review := map[string]any{"id": "2026-W53", "state": "ready", "title": "Review"}
			if booking {
				review["meeting"] = map[string]string{"state": "booked", "todo_id": "example-booking", "at": due.Format(time.RFC3339)}
			}
			seed[weeklyRecord] = review
		}
		if rapid.Bool().Draw(rt, "preferences") {
			seed["assistant"] = json.RawMessage(`{"weekly_review":{"weekday":3,"time":"14:30","enabled":true},"keep":true}`)
		}
		if rapid.Bool().Draw(rt, "prior manager") {
			seed["extension_sandbox"] = map[string]bool{"seeded": true}
		}
		switch rapid.IntRange(0, 2).Draw(rt, "choice") {
		case 1:
			seed["modules"] = db.ModuleSwitch{Enabled: []string{reviews.WeeklyID}}
		case 2:
			seed["modules"] = db.ModuleSwitch{Disabled: []string{reviews.WeeklyID}}
		}
		if rapid.Bool().Draw(rt, "claimed") {
			seed[weeklyClaim] = true
		}
		removed := rapid.IntRange(0, 3).Draw(rt, "uninstalled") == 0
		purge := removed && rapid.Bool().Draw(rt, "purge after retention")
		byGeneration := purge && rapid.Bool().Draw(rt, "purge one generation")
		publicID := reviews.WeeklyID
		if purge && rapid.Bool().Draw(rt, "renamed before uninstall") {
			publicID = "renamed-package"
		}
		if removed && !purge {
			seed["migrations.builtin_stop_shell."+reviews.WeeklyID] = true
		}
		occupied := rapid.IntRange(0, 3).Draw(rt, "occupied") == 0
		market := retiredMarketRow(reviews.WeeklyID, retiredWeeklyReviewManifest)
		restarts := rapid.IntRange(1, 3).Draw(rt, "restarts")
		_, cacheCompiled := builtinext.LookupProgram(cacheID)
		savedCache := !cacheCompiled && rapid.Bool().Draw(rt, "saved cache row")
		if savedCache {
			sw, _ := seed["modules"].(db.ModuleSwitch)
			if rapid.Bool().Draw(rt, "cache disabled") {
				sw.Disabled = append(sw.Disabled, cacheID)
			} else {
				sw.Enabled = append(sw.Enabled, cacheID)
			}
			seed["modules"] = sw
		}
		var want, cacheWant string
		defaults, rows := drawRetiredDefaults(rt)
		var staged map[string]bool
		var referenceInserted bool
		for _, compiled := range []bool{true, false} {
			resetImport(t, d)
			mustImport(t, d.PutSettings(ctx, seed))
			if booking {
				importSQL(t, d, `INSERT INTO todos(id,title,item_type,origin,due_at) VALUES('example-booking','Meeting','personal','',$1)`, due)
			}
			if rang {
				seedLegacyCall(t, d, due)
			}
			if purge {
				row := retainMarketForPurge(t, d, market.ID, publicID)
				purgeRetiredData(t, d, dir, row, byGeneration)
				if !retiredStopShell(t, d, market.ID) {
					rt.Fatal("purging the final retention lost the owner's removal")
				}
			}
			if occupied {
				mustImport(t, d.PutExtension(ctx, market))
			}
			if savedCache {
				mustImport(t, d.PutExtension(ctx, legacyCacheRow()))
				r := importRegistry(t, d, dir)
				r.HoldBuiltin(reviews.WeeklyID)
				holdRetiredDefaults(r)
				if compiled {
					addImportBuiltin(t, r, cacheID)
				}
				mustImport(t, r.Load(ctx))
				if compiled {
					cacheWant = importResult(t, d)
				} else if got := importResult(t, d); got != cacheWant {
					rt.Fatalf("saved cache row differs: compiled %s, retired %s", cacheWant, got)
				}
			}
			before := importSnapshot(t, d)
			load := func() {
				r := importRegistry(t, d, dir)
				r.HoldBuiltin(cacheID)
				holdRetiredDefaults(r)
				if compiled {
					addImportBuiltin(t, r, reviews.WeeklyID)
				}
				mustImport(t, r.Load(ctx))
			}
			load()
			if compiled {
				referenceInserted = countPlugins(t, d, reviews.WeeklyID) > 0 && !occupied && !removed
				want = importResult(t, d)
			} else if !referenceInserted {
				// No import: no marker, old-producer fence or disabled stop shell.
				if importSnapshot(t, d) != before {
					rt.Fatal("empty, occupied or removed slot was written")
				}
			} else if got := importResult(t, d); got != want {
				rt.Fatalf("compiled %s, retired %s", want, got)
			}
			after := importSnapshot(t, d)
			for range restarts {
				load()
				if importSnapshot(t, d) != after {
					rt.Fatalf("second import with compiled=%t", compiled)
				}
			}

			if !defaultsRemoved {
				continue
			}
			// Replay the same release state with and without the intermediate
			// default-on bootstrap, then remove the programs in both runs.
			resetImport(t, d)
			mustImport(t, d.PutSettings(ctx, defaults))
			for _, row := range rows {
				mustImport(t, d.PutExtension(ctx, row))
			}
			if !compiled {
				// The same old database gives Core either no receipt or a disabled
				// producer. Its receipt-only declarations must leave every slot alone.
				for _, id := range retiredDefaults {
					entry := core[id]
					wrote, err := d.BackfillRetiredBuiltin(ctx, id, entry.Manifest(), entry.Evidence(), false)
					mustImport(t, err)
					if wrote {
						rt.Fatalf("Core bypassed the saved disable for %s", id)
					}
				}
			} else {
				r := importRegistry(t, d, dir)
				r.HoldBuiltin(cacheID)
				r.HoldBuiltin(reviews.WeeklyID)
				sw, err := settings.ReadModuleSwitch(ctx, d)
				mustImport(t, err)
				off := sw.Off(nil)
				for _, id := range retiredDefaults {
					if slices.Contains(off, id) {
						r.HoldBuiltin(id)
					} else {
						addImportBuiltin(t, r, id)
					}
				}
				mustImport(t, r.Load(ctx))
				staged = map[string]bool{}
				for _, id := range retiredDefaults {
					p := r.SnapshotExact(id)
					staged[id] = p != nil && p.Record.Enabled
				}
			}
			for start := range restarts + 1 {
				r := importRegistry(t, d, dir)
				r.Bootstraps = nil
				mustImport(t, r.Load(ctx))
				got := map[string]bool{}
				for _, id := range retiredDefaults {
					p := r.Orphan(id)
					got[id] = p != nil && p.Record.Enabled
				}
				if !maps.Equal(got, staged) {
					rt.Fatalf("compiled=%t start=%d switches=%v, staged=%v", compiled, start, got, staged)
				}
				if start > 0 && importSnapshot(t, d) != after {
					rt.Fatal("default-on restart changed the database")
				}
				after = importSnapshot(t, d)
			}
		}
	})
}

// Market renames keep the installation generation and its original storage key.
func retainMarketForPurge(t *testing.T, d *db.DB, slot, public string) extension.Record {
	t.Helper()
	ctx := t.Context()
	market := func(id string) extension.Record {
		raw, ok := extension.RetiredBuiltinManifest(id)
		if !ok {
			raw = json.RawMessage(`{"id":"` + id + `"}`)
		}
		return retiredMarketRow(id, raw)
	}
	row := market(slot)
	mustImport(t, d.PutExtension(ctx, row))
	if public != slot {
		old := row
		row = market(public)
		row.StorageID, row.PreviousID, row.Aliases = old.ID, old.ID, []string{old.ID}
		row.NewInstallation, row.InstalledAt = false, old.InstalledAt
		row.ExpectedID, row.ExpectedVersion = old.ID, old.Version
		mustImport(t, d.PutExtensionPlan(ctx, []extension.Record{row}))
	}
	mustImport(t, d.DeleteExtensionRecordRetainingData(ctx, row, true))
	return row
}

func purgeRetiredData(t *testing.T, d *db.DB, dir string, row extension.Record, byGeneration bool) {
	t.Helper()
	ctx := t.Context()
	reg := importRegistry(t, d, dir)
	if !byGeneration {
		mustImport(t, reg.PurgeRetained(ctx, row.ID, "owner"))
		return
	}
	scope := extension.StorageScope{Owner: true, PublicID: row.ID, InstalledAt: row.InstalledAt}
	removed, err := reg.PurgeRetainedSpace(ctx, scope, "settings", "owner")
	mustImport(t, err)
	if !removed {
		t.Fatal("retained settings were not purged")
	}
}

func resetImport(t *testing.T, d *db.DB) {
	importSQL(t, d, `DELETE FROM todo_appointments; DELETE FROM urgent_calls; DELETE FROM todos;
		DELETE FROM extension_import_sources; DELETE FROM plugins`)
	importSQL(t, d, `DELETE FROM settings WHERE key <> $1`, db.ManagerWriterLeaseKey)
}

// Before v0.18 the old modules had only the saved switch. The first three
// defaults got rows in v0.18, history in v0.19. Starting in v0.27 the default
// lives in memory until the owner edits it, while earlier rows survive.
func drawRetiredDefaults(rt *rapid.T) (map[string]any, []extension.Record) {
	version := rapid.IntRange(10, 28).Draw(rt, "release")
	seed := map[string]any{"extension_sandbox": map[string]bool{"seeded": true}}
	if version >= 19 {
		seed[db.BuiltinPriorManagerKey] = rapid.Bool().Draw(rt, "upgraded")
	}
	var rows []extension.Record
	var sw db.ModuleSwitch
	if rapid.Bool().Draw(rt, "parent off") {
		sw.Disabled = append(sw.Disabled, "knowledge-ui")
	}
	for _, id := range retiredDefaults {
		if version == 10 && (id == "second-opinion" || id == "web-publishing") {
			continue
		}
		choice := rapid.SampledFrom([]string{"default", "on", "off"}).Draw(rt, id)
		if version < 18 || version == 18 && id == "knowledge-history" {
			switch choice {
			case "on":
				sw.Enabled = append(sw.Enabled, id)
			case "off":
				sw.Disabled = append(sw.Disabled, id)
			}
			continue
		}
		seed["migrations.default_on_builtin."+id] = true
		sw.Disabled = append(sw.Disabled, id)
		if version >= 27 && rapid.Bool().Draw(rt, id+" removed") {
			seed["migrations.builtin_stop_shell."+id] = true
			continue
		}
		if version >= 27 && choice == "default" {
			continue
		}
		manifest, _ := extension.RetiredBuiltinManifest(id)
		row := retiredMarketRow(id, manifest)
		row.Source, row.Origin, row.Enabled = extension.SourceBuiltin, "", choice != "off"
		rows = append(rows, row)
	}
	seed[db.ModulesSettingKey] = sw
	return seed, rows
}
