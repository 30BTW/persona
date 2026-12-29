//go:build !persona_core_only && persona_without_weekly_review

package all

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/appointments"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

func TestRetiredImportOfficialAdoption(t *testing.T) {
	market, record, entry := signedRetiredMarket(t, reviews.WeeklyID)
	for _, version := range []string{"v0.10.1", "v0.17.0", "disabled"} {
		t.Run(version, func(t *testing.T) {
			ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
			if version == "disabled" {
				seedRelease(t, d, "v0.17.0")
				mustImport(t, d.PutSetting(ctx, "modules", db.ModuleSwitch{Disabled: []string{reviews.WeeklyID}}))
			} else {
				seedRelease(t, d, version)
			}
			long := addLongReview(t, d)
			due := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
			seedLegacyCall(t, d, due)
			mustImport(t, d.PutExtensionMarket(ctx, record))
			r := restartImport(t, d, dir)
			orphan := r.Orphan(reviews.WeeklyID)
			if orphan == nil || orphan.Record.Enabled != (version != "disabled") {
				t.Fatal("wrong switch or missing installation")
			}
			var claimed bool
			found, err := d.Setting(ctx, weeklyClaim, &claimed)
			mustImport(t, err)
			if !found || !claimed {
				t.Fatal("missing import receipt")
			}
			sw, err := settings.ReadModuleSwitch(ctx, d)
			mustImport(t, err)
			if !slices.Contains(sw.Disabled, reviews.WeeklyID) || slices.Contains(sw.Off(nil), reviews.WeeklyID) {
				t.Fatal("old producer fence should not hold the successor")
			}
			saved := importSnapshot(t, d)
			r = restartImport(t, d, dir)
			if importSnapshot(t, d) != saved {
				t.Fatal("second start changed the import")
			}
			pv, err := r.PreviewMarket(ctx, market, record.ID, entry, "")
			mustImport(t, err)
			p, err := r.AutoAdoptPlan(ctx, pv.ID, pv.Digest, "automatic")
			if version == "disabled" {
				if !errors.Is(err, extension.ErrIdentity) || importSnapshot(t, d) != saved {
					t.Fatalf("disabled row changed: %v", err)
				}
				return
			}
			mustImport(t, err)
			if !p.Record.VerifiedLegacyDataOwner() || !p.Record.InstalledAt.Equal(orphan.Record.InstalledAt) {
				t.Fatal("official package lost the original generation")
			}
			// Even a verified successor owns the slot. A late legacy write
			// must not trigger another retirement when the manager restarts.
			mustImport(t, d.PutSetting(ctx, "weekly_review.pushed", map[string]string{"week": "2026-W53"}))
			adopted := importSnapshot(t, d)
			p = restartImport(t, d, dir).SnapshotExact(reviews.WeeklyID)
			if p == nil || p.Problem != "" || !p.Record.Enabled || !p.Record.VerifiedLegacyDataOwner() || importSnapshot(t, d) != adopted {
				t.Fatalf("lost installed package on restart: %+v", p)
			}
			checkImportedWeekly(t, d, p.Record, long, due)
		})
	}
}

type importPhone struct {
	urgentcall.Host
	d *db.DB
}

func (p importPhone) Store() platform.Store { return p.d }

type importCalls struct {
	appointments.Host
	d *db.DB
}

func (h importCalls) Calls() *urgentcall.Component { return urgentcall.New(importPhone{d: h.d}) }

func checkImportedWeekly(t *testing.T, d *db.DB, row extension.Record, long string, due time.Time) {
	t.Helper()
	var state storage.State
	mustImport(t, d.QueryRow(t.Context(), `SELECT state FROM extension_storage_spaces WHERE plugin=$1 AND installed_at=$2`, row.StorageKey(), row.InstalledAt).Scan(&state))
	mustImport(t, state.Validate())
	read := func(key string, dst any) {
		t.Helper()
		raw, err := state.ReadArchive(row.Granted.Storage, key, func(data []byte) (string, int, error) {
			var ref struct {
				Blob  string
				Bytes int
			}
			err := json.Unmarshal(data, &ref)
			return ref.Blob, ref.Bytes, err
		})
		mustImport(t, err)
		mustImport(t, json.Unmarshal(raw, dst))
	}
	var index assistantwire.WeeklyReviewList
	read("index", &index)
	if len(index.Reviews) != 2 || index.Reviews[0].ID != "2026-W53" || index.Reviews[1].ID != "2026-W52" {
		t.Fatal("missing reviews in the imported index")
	}
	var large assistantwire.WeeklyReview
	read("review.2026-W52", &large)
	if len(state.Blobs) != 1 || len(large.Pages) != 1 || large.Pages[0].Lead != long {
		t.Fatal("large review lost")
	}
	for key, source := range map[string]string{"review.2026-W53": weeklyRecord, "settings": "assistant.weekly_review"} {
		var original, got map[string]any
		mustImport(t, d.QueryRow(t.Context(), `SELECT value FROM extension_import_sources WHERE extension_key=$1 AND setting=$2`, row.ID, source).Scan(&original))
		read(key, &got)
		if !reflect.DeepEqual(got, original) {
			t.Fatalf("changed %s", key)
		}
	}
	var clock struct{ Call wire.AppointmentCallReceipt }
	read("meeting", &clock)
	owner := assistantwire.AppointmentInstallation{Extension: reviews.WeeklyID, StorageID: reviews.WeeklyID, InstalledAt: row.InstalledAt}
	ctx := assistantwire.WithAppointmentCaller(t.Context(), owner, func() bool { return true })
	booking, err := d.Appointment(ctx, owner, "2026-W53")
	mustImport(t, err)
	if booking.TodoID != "example-booking" || !booking.DueAt.Equal(due) || clock.Call == "" || clock.Call == "example-call" {
		t.Fatal("lost booked todo or call receipt")
	}
	occurrence := wire.AppointmentOccurrence{ExternalRef: booking.Ref, Binding: booking.Binding, ExpectedDueAt: due}
	request, err := json.Marshal(wire.AppointmentRingParams{Occurrence: occurrence, Mode: wire.AppointmentRingModeAutomatic, Brief: "Weekly review"})
	mustImport(t, err)
	before := importSnapshot(t, d)
	result, err := appointments.Request(ctx, "appointments.ring", request, importCalls{d: d}, d, "", time.UTC, "en")
	mustImport(t, err)
	if result.(wire.AppointmentRingResult).Receipt != clock.Call || importSnapshot(t, d) != before {
		t.Fatal("automatic ring did not replay the original receipt")
	}
}
