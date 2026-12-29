//go:build !persona_core_only && persona_without_weekly_review

package all

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reviews"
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
	mustImport(t, r.AddStandardBuiltin(m, false, nil))
	r.AllowBuiltinHandoff(id)
}

func TestRetiredImportMatchesCompiled(t *testing.T) {
	d, dir := retiredUninstallDB(t), t.TempDir()
	ctx := t.Context()
	due := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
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
		var referenceInserted bool
		for _, compiled := range []bool{true, false} {
			importSQL(t, d, `DELETE FROM todo_appointments; DELETE FROM urgent_calls; DELETE FROM todos;
				DELETE FROM extension_import_sources; DELETE FROM plugins`)
			importSQL(t, d, `DELETE FROM settings WHERE key <> $1`, db.ManagerWriterLeaseKey)
			mustImport(t, d.PutSettings(ctx, seed))
			if booking {
				importSQL(t, d, `INSERT INTO todos(id,title,item_type,origin,due_at) VALUES('example-booking','Meeting','personal','',$1)`, due)
			}
			if rang {
				seedLegacyCall(t, d, due)
			}
			if purge {
				mustImport(t, d.PutExtension(ctx, market))
				mustImport(t, d.DeleteExtensionRecordRetainingData(ctx, market, true))
				r := importRegistry(t, d, dir)
				if byGeneration {
					scope := extension.StorageScope{Owner: true, PublicID: market.ID, InstalledAt: market.InstalledAt}
					_, err := r.PurgeRetainedSpace(ctx, scope, "settings", "owner")
					mustImport(t, err)
				} else {
					mustImport(t, r.PurgeRetained(ctx, market.ID, "owner"))
				}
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
		}
	})
}
