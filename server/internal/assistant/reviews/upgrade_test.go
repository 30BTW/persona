package reviews

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	weeklyreview "github.com/nwverse/persona/server/extensions/weekly-review"
	"github.com/nwverse/persona/server/internal/assistant/appointments"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

func TestMain(main *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == WeeklyID {
		if err := weeklyreview.Run(context.Background(), "dev"); err != nil {
			panic(err)
		}
		return
	}
	extension.Official = extension.OfficialMarket{}
	builtinext.RegisterStandard(builtinext.StandardExtension{Module: WeeklyID, Subcommand: WeeklyID, Manifest: weeklyreview.Manifest, Locales: weeklyreview.Locales, Run: weeklyreview.Run})
	os.Exit(dbtest.Main(main))
}

func reviewDatabase(test *testing.T) *db.DB {
	test.Helper()
	address := os.Getenv(dbtest.Env)
	if address == "" {
		test.Skip(dbtest.Env + " not set")
	}
	ctx := test.Context()
	database, err := db.Open(ctx, address, db.ManagerSet)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(database.Close)
	database.UseTodoState(statestore.Machine{})
	if err := database.TruncateForTest(ctx); err != nil {
		test.Fatal(err)
	}
	lease, err := database.AcquireManagerWriterLease(ctx, "upgrade-test", 5*time.Minute)
	if err != nil || lease == nil {
		test.Fatalf("lease: %v", err)
	}
	database.SetWriterLease(lease)
	return database
}

func putLegacy(test *testing.T, database *db.DB, key string, value any) {
	test.Helper()
	if err := database.PutSetting(test.Context(), key, value); err != nil {
		test.Fatal(err)
	}
}

func weeklyRegistry(test *testing.T, database *db.DB, prior bool) *extension.Registry {
	test.Helper()
	registry := extension.NewRegistry(test.TempDir(), database, nil, 0)
	manifest, err := extension.Parse(weeklyreview.Manifest)
	if err != nil {
		test.Fatal(err)
	}
	if err := registry.AddStandardBuiltin(manifest, false, nil); err != nil {
		test.Fatal(err)
	}
	registry.AllowBuiltinHandoff(WeeklyID)
	registry.Bootstraps = map[string]extension.BuiltinBootstrap{WeeklyID: WeeklyBootstrap(prior, time.UTC)}
	return registry
}

func loadWeekly(test *testing.T, database *db.DB, prior bool) *extension.Registry {
	test.Helper()
	registry := weeklyRegistry(test, database, prior)
	if err := registry.Load(test.Context()); err != nil {
		test.Fatal(err)
	}
	return registry
}

func TestWeeklyUpgradeConcurrentLoad(test *testing.T) {
	database := reviewDatabase(test)
	putLegacy(test, database, "weekly_review.review.2026-W40", json.RawMessage(`{"id":"2026-W40","state":"ready"}`))
	first, second := weeklyRegistry(test, database, false), weeklyRegistry(test, database, false)
	results := make(chan error, 2)
	for _, registry := range []*extension.Registry{first, second} {
		go func() { results <- registry.Load(test.Context()) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			test.Error(err)
		}
	}
	left, right := first.SnapshotExact(WeeklyID), second.SnapshotExact(WeeklyID)
	if left.Problem != "" || right.Problem != "" || !left.Record.Enabled || !right.Record.Enabled || !left.Record.InstalledAt.Equal(right.Record.InstalledAt) {
		test.Fatalf("competing loads disagreed: %v %v %s %s", left.Problem, right.Problem, left.Record.InstalledAt, right.Record.InstalledAt)
	}
}

func installedWeekly(test *testing.T, database *db.DB, prior, enabled bool) extension.Record {
	test.Helper()
	provider := loadWeekly(test, database, prior).SnapshotExact(WeeklyID)
	if provider.Problem != "" || provider.Record.Enabled != enabled || !provider.Record.TrustedBuiltin() {
		test.Fatalf("bootstrap problem %q, enabled=%v, installed=%v", provider.Problem, provider.Record.Enabled, provider.Record.InstalledAt)
	}
	return provider.Record
}

func savedState(test *testing.T, database *db.DB) storage.State {
	test.Helper()
	var state storage.State
	if err := database.QueryRow(test.Context(), `SELECT state FROM extension_storage_spaces WHERE plugin=$1`, WeeklyID).Scan(&state); err != nil {
		test.Fatal(err)
	}
	if err := state.Validate(); err != nil {
		test.Fatal(err)
	}
	return state
}

func TestWeeklyUpgradeChoices(test *testing.T) {
	for _, choice := range []struct {
		name           string
		prior, enabled bool
		switches       db.ModuleSwitch
	}{
		{"fresh", false, false, db.ModuleSwitch{}},
		{"existing defaults", true, true, db.ModuleSwitch{}},
		{"explicit disable", true, false, db.ModuleSwitch{Disabled: []string{WeeklyID}}},
		{"explicit enable", false, true, db.ModuleSwitch{Enabled: []string{WeeklyID}}},
	} {
		test.Run(choice.name, func(test *testing.T) {
			database := reviewDatabase(test)
			putLegacy(test, database, "assistant", json.RawMessage(`{"other":true}`))
			putLegacy(test, database, "modules", choice.switches)
			putLegacy(test, database, "weekly_review.review.2026-W34", json.RawMessage(`null`))
			first := installedWeekly(test, database, choice.prior, choice.enabled)
			putLegacy(test, database, "modules", db.ModuleSwitch{Disabled: []string{WeeklyID}})
			second := installedWeekly(test, database, true, choice.enabled)
			if !first.InstalledAt.Equal(second.InstalledAt) || !first.UpdatedAt.Equal(second.UpdatedAt) {
				test.Fatal("repeat import changed the installation")
			}
		})
	}
}

func TestWeeklyUpgradePreservesAuthorityAndPurge(test *testing.T) {
	database := reviewDatabase(test)
	ctx := test.Context()
	row := installedWeekly(test, database, true, true)
	var removed string
	if err := database.QueryRow(ctx, `DELETE FROM settings WHERE key=$1 RETURNING key`, weeklyMarker).Scan(&removed); err != nil {
		test.Fatal(err)
	}
	putLegacy(test, database, "weekly_review.review.2026-W40", json.RawMessage(`{"id":"2026-W40","state":"ready"}`))
	putLegacy(test, database, "modules", db.ModuleSwitch{Disabled: []string{WeeklyID}})
	next := installedWeekly(test, database, false, true)
	if !next.UpdatedAt.Equal(row.UpdatedAt) || len(savedState(test, database).Entries) != 1 {
		test.Fatal("authoritative installation overwritten")
	}
	if err := database.DeleteExtensionRecordRetainingData(ctx, next, false); err != nil {
		test.Fatal(err)
	}
	reinstalled := installedWeekly(test, database, true, false)
	data, err := database.DormantBuiltinStorage(ctx, reinstalled)
	if err != nil || data != nil || reinstalled.InstalledAt.Equal(row.InstalledAt) {
		test.Fatalf("purge restored old data: %s %v", data, err)
	}
}

type replayHost struct {
	appointments.Host
	phone *replayPhone
}

type replayPhone struct {
	urgentcall.Host
	database *db.DB
}

func (phone replayPhone) Store() platform.Store      { return phone.database }
func (host replayHost) Calls() *urgentcall.Component { return urgentcall.New(host.phone) }

func TestWeeklyUpgradeBookingAndRing(test *testing.T) {
	for _, interrupted := range []bool{false, true} {
		database := reviewDatabase(test)
		ctx := test.Context()
		due := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		todo := appointments.PersonalTodo("Meeting", "", due)
		if err := database.CreateTodo(ctx, todo); err != nil {
			test.Fatal(err)
		}
		call := urgentcall.NewReviewCall("2026-W40", "Meeting", "Review", due)
		call.State, call.Conversation = urgentcall.CallAnswered, "prior-conversation"
		if err := database.InsertUrgentCall(ctx, call); err != nil {
			test.Fatal(err)
		}
		putLegacy(test, database, "weekly_review.review.2026-W40", json.RawMessage(`{"id":"2026-W40","state":"ready","meeting":{"state":"booked","todo_id":"`+todo.ID+`","at":"2026-10-01T12:00:00Z"}}`))
		if !interrupted {
			putLegacy(test, database, "weekly_review.meeting", meetingClock{Review: "2026-W40", At: due.Format(time.RFC3339), Call: wire.AppointmentCallReceipt(call.ID)})
		}
		row := installedWeekly(test, database, false, true)
		installedWeekly(test, database, true, true)
		owner := assistantwire.AppointmentInstallation{Extension: WeeklyID, StorageID: WeeklyID, InstalledAt: row.InstalledAt}
		ctx = assistantwire.WithAppointmentCaller(ctx, owner, func() bool { return true })
		booking, err := database.Appointment(ctx, owner, "2026-W40")
		if err != nil || booking.TodoID != todo.ID || booking.Binding == "" || !booking.DueAt.Equal(due) {
			test.Fatalf("adopted booking: %+v %v", booking, err)
		}
		state := savedState(test, database)
		raw, err := state.ReadArchive(row.Granted.Storage, "meeting", nil)
		var clock meetingClock
		if err != nil || json.Unmarshal(raw, &clock) != nil || clock.Call == "" || string(clock.Call) == call.ID || clock.At != due.Format(time.RFC3339) || clock.State != "answered" {
			test.Fatalf("clock: %s %v", raw, err)
		}
		occurrence := wire.AppointmentOccurrence{ExternalRef: booking.Ref, Binding: booking.Binding, ExpectedDueAt: due}
		request, _ := json.Marshal(wire.AppointmentRingParams{Occurrence: occurrence, Mode: wire.AppointmentRingModeAutomatic, Brief: "Weekly review"})
		host := replayHost{phone: &replayPhone{database: database}}
		result, err := appointments.Request(ctx, "appointments.ring", request, host, database, "", time.UTC, "en")
		if err != nil || result.(wire.AppointmentRingResult).Receipt != clock.Call {
			test.Fatalf("automatic replay: %+v %v", result, err)
		}
	}
}

func TestWeeklyUpgradeAtomicRetry(test *testing.T) {
	database := reviewDatabase(test)
	ctx := test.Context()
	key := "weekly_review.review.2026-W43"
	putLegacy(test, database, key, json.RawMessage(`{"id":"2026-W43","state":"ready"}`))
	putLegacy(test, database, "weekly_review.digest.2026-10-24", json.RawMessage(`{"date":"2026-10-24","text":"`+strings.Repeat("a", storage.ValueMost+1)+`"}`))
	registry := loadWeekly(test, database, true)
	failed := registry.SnapshotExact(WeeklyID)
	if failed.Problem == "" || failed.Record.Enabled || registry.CanHandoffBuiltin(WeeklyID) || registry.SetEnabled(ctx, WeeklyID, true, "test") == nil {
		test.Fatal("failed import admitted a producer")
	}
	var marker bool
	if found, err := database.Setting(ctx, weeklyMarker, &marker); found || err != nil {
		test.Fatalf("failure left a marker: %t %v", found, err)
	}
	if rows, err := database.Extensions(ctx); err != nil || len(rows) != 0 {
		test.Fatalf("partial install: %d rows, %v", len(rows), err)
	}
	var legacy assistantwire.WeeklyReview
	if found, err := database.Setting(ctx, key, &legacy); !found || err != nil || legacy.ID != "2026-W43" {
		test.Fatalf("lost legacy data: %+v, %v", legacy, err)
	}
	putLegacy(test, database, "weekly_review.digest.2026-10-24", json.RawMessage(`null`))
	if err := registry.Load(ctx); err != nil || !registry.SnapshotExact(WeeklyID).Record.Enabled {
		test.Fatalf("retry did not activate: %v", err)
	}
	if _, err := database.TakeoverManagerWriterLease(ctx, "successor", time.Minute); err != nil {
		test.Fatal(err)
	}
	stale := loadWeekly(test, database, true).SnapshotExact(WeeklyID)
	if stale.Record.Enabled || !strings.Contains(stale.Problem, db.ErrWriterLeaseLost.Error()) {
		test.Fatalf("retired writer activated: %v", stale.Problem)
	}
}

func TestWeeklyUpgradeRejectsWrongOwner(test *testing.T) {
	database := reviewDatabase(test)
	var id string
	if err := database.QueryRow(test.Context(), `INSERT INTO todos(id,title,item_type,origin,due_at) VALUES('task','Task','task','conversation',now()) RETURNING id`).Scan(&id); err != nil {
		test.Fatal(err)
	}
	putLegacy(test, database, "weekly_review.review.2026-W42", json.RawMessage(`{"id":"2026-W42","state":"ready","meeting":{"state":"booked","todo_id":"task"}}`))
	failed := loadWeekly(test, database, true).SnapshotExact(WeeklyID)
	if failed.Record.Enabled || failed.Problem != db.ErrAppointmentDenied.Error() {
		test.Fatalf("wrong booking owner: %s", failed.Problem)
	}
}

func TestWeeklyUpgradeFencesCallByReviewAndDueTime(test *testing.T) {
	database := reviewDatabase(test)
	ctx := test.Context()
	due := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	todo := appointments.PersonalTodo("Meeting", "", due)
	if err := database.CreateTodo(ctx, todo); err != nil {
		test.Fatal(err)
	}
	call := urgentcall.NewReviewCall("2026-W41", "Older meeting", "Review", due)
	if err := database.InsertUrgentCall(ctx, call); err != nil {
		test.Fatal(err)
	}
	putLegacy(test, database, "weekly_review.review.2026-W42", json.RawMessage(`{"id":"2026-W42","state":"ready","meeting":{"state":"booked","todo_id":"`+todo.ID+`"}}`))
	clock := meetingClock{Review: "2026-W42", At: due.Format(time.RFC3339), Call: wire.AppointmentCallReceipt(call.ID), State: "ringing"}
	putLegacy(test, database, "weekly_review.meeting", clock)
	failed := loadWeekly(test, database, true).SnapshotExact(WeeklyID)
	if failed.Problem == "" || failed.Record.Enabled {
		test.Fatal("unrelated call adopted")
	}
	var count int
	if err := database.QueryRow(ctx, `SELECT count(*) FROM todo_appointments`).Scan(&count); err != nil || count != 0 {
		test.Fatalf("partial booking survived rollback: %d %v", count, err)
	}
	previous := urgentcall.NewReviewCall("2026-W42", "Before rescheduling", "Review", due.Add(-time.Hour))
	if err := database.InsertUrgentCall(ctx, previous); err != nil {
		test.Fatal(err)
	}
	clock.Call = wire.AppointmentCallReceipt(previous.ID)
	clock.At = due.Add(-time.Hour).Format(time.RFC3339)
	putLegacy(test, database, "weekly_review.meeting", clock)
	row := installedWeekly(test, database, true, true)
	state := savedState(test, database)
	raw, err := state.ReadArchive(row.Granted.Storage, "meeting", nil)
	var saved meetingClock
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Call != "" {
		test.Fatalf("old call id escaped: %s %v", raw, err)
	}
	if err := database.QueryRow(ctx, `SELECT count(*) FROM appointment_call_receipts`).Scan(&count); err != nil || count != 0 {
		test.Fatalf("old occurrence suppressed the new booking: %d %v", count, err)
	}
}
