package activity

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
)

var testNow = time.Date(2026, 12, 23, 15, 30, 0, 0, time.UTC)

const testPhone = "dev_selected"

func newActivity(t *testing.T, selected string, transport devices.DeviceTransport) *Activity {
	t.Helper()
	clock := healthtest.NewClock(testNow)
	phone, err := devices.New(devices.Options{
		DeviceID: selected, Store: devices.NewMemoryStore(), Transport: transport, Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	return New(phone, nil, clock, time.UTC)
}

func testRequest(lang string) healthapi.PageRequest {
	return healthapi.PageRequest{UIRequest: &ext.UIRequest{UIParams: wire.UIParams{
		Locale: lang, State: healthapi.StateForArea(healthapi.AreaActivity), UIVersion: 17,
	}}}
}

func component(t *testing.T, view *wire.View, key string) wire.Component {
	t.Helper()
	for _, section := range view.Sections {
		for _, item := range section.Items {
			if item.Key == key {
				return item
			}
		}
	}
	t.Fatalf("component %q not found", key)
	return wire.Component{}
}

func chartPoints(t *testing.T, view *wire.View, key string) []wire.ChartPoint {
	t.Helper()
	chart := component(t, view, key)
	if chart.Type != "chart" || len(chart.Series) != 1 {
		t.Fatalf("%s = %+v, want one chart series", key, chart)
	}
	return chart.Series[0].Points
}

func TestActivityTrendsPreserveOnlyRecordedZeroes(t *testing.T) {
	transport := devices.NewMemoryTransport(devices.Device{
		ID: testPhone, Online: true, Permission: devices.PermissionGranted,
		ProtocolVersions: []int{devices.ProtocolVersion},
	})
	a := newActivity(t, testPhone, transport)
	today := calendarDate(testNow, time.UTC)
	yesterday := today.AddDate(0, 0, -1)
	transport.AddSummaries(
		devices.Summary{Type: devices.TypeSteps, Value: 0, Start: today, End: testNow},
		devices.Summary{Type: devices.TypeActiveEnergy, Value: 0, Start: yesterday, End: today},
		devices.Summary{Type: devices.TypeActiveEnergy, Value: 215, Start: today, End: testNow},
		devices.Summary{Type: devices.TypeSleep, Value: 0, Start: yesterday, End: today},
		devices.Summary{Type: devices.TypeSleep, Value: 445, Start: today, End: testNow},
		devices.Summary{Type: devices.TypeHeartRate, Value: 72.5, Start: today, End: testNow},
	)
	transport.AddRecords(devices.Record{ID: "steps-sample", DeviceID: testPhone, Type: devices.TypeSteps, Start: today})

	req := testRequest("en")
	view, err := a.Render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatal(err)
	}
	points := chartPoints(t, view, "trend-steps")
	if !points[5].Missing || points[6].Missing || points[6].Value != 0 {
		t.Errorf("steps points = %+v", points)
	}
	for key, want := range map[string]float64{"trend-active_energy": 215, "trend-sleep": 445, "trend-heart_rate": 72.5} {
		points := chartPoints(t, view, key)
		if !points[5].Missing || points[6].Missing || points[6].Value != want {
			t.Errorf("%s points = %+v", key, points)
		}
	}
	status, err := a.HealthStatus(t.Context(), healthapi.StatusRequest{Locale: "en", Now: testNow})
	if err != nil || status.Value != "0 steps" {
		t.Errorf("home real zero = %+v, %v", status, err)
	}

	req.UIVersion = 16
	older, err := a.Render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"trend-steps", "trend-active_energy", "trend-sleep", "trend-heart_rate"} {
		if points := chartPoints(t, older, key); len(points) != 1 || points[0].Missing {
			t.Errorf("older UI %s points = %+v", key, points)
		}
	}
	if chart := component(t, older, "trend-heart_rate"); chart.Kind != wire.ChartKindBar {
		t.Errorf("older UI should use bars for sparse heart-rate points, got %q", chart.Kind)
	}
}

func TestActivitySeparatesPhoneStatesAndEmptyReadings(t *testing.T) {
	for _, test := range []struct {
		name, selected string
		online         bool
		permission     devices.Permission
		stateKey       string
	}{
		{"unselected", "", true, devices.PermissionGranted, "state.no_device"},
		{"offline", testPhone, false, devices.PermissionUnknown, "state.offline"},
		{"permission required", testPhone, true, devices.PermissionUnknown, "state.permission_required"},
		{"permission denied", testPhone, true, devices.PermissionDenied, "state.permission_denied"},
		{"no records", testPhone, true, devices.PermissionGranted, "summary.empty"},
	} {
		for _, lang := range []string{"en", "zh-Hans", "ja"} {
			t.Run(test.name+"/"+lang, func(t *testing.T) {
				transport := devices.NewMemoryTransport(devices.Device{
					ID: testPhone, Online: test.online, Permission: test.permission, ProtocolVersions: []int{devices.ProtocolVersion},
				})
				a := newActivity(t, test.selected, transport)
				status, err := a.HealthStatus(t.Context(), healthapi.StatusRequest{Locale: lang, Now: testNow})
				if err != nil || status.Value != "" || status.Detail != messages[lang][test.stateKey] {
					t.Fatalf("home status = %+v, %v", status, err)
				}
				page, err := a.Render(t.Context(), testRequest(lang))
				if err != nil {
					t.Fatal(err)
				}
				if test.name == "no records" {
					item := component(t, page, "trend-steps")
					if item.Type != "text" || !strings.Contains(item.Text, messages[lang]["metric.empty"]) {
						t.Fatalf("empty steps = %+v", item)
					}
				} else if item := component(t, page, "phone-status"); item.Text != status.Detail {
					t.Errorf("page status = %q, want %q", item.Text, status.Detail)
				}
				checkPhoneNavigation(t, page)
			})
		}
	}

	transport := devices.NewMemoryTransport(devices.Device{
		ID: testPhone, Online: true, Permission: devices.PermissionGranted,
		ProtocolVersions: []int{devices.ProtocolVersion},
		Types:            []devices.TypeSupport{{Type: devices.TypeSteps, Read: true}},
	})
	a := newActivity(t, testPhone, transport)
	page, err := a.Render(t.Context(), testRequest("en"))
	if err != nil {
		t.Fatal(err)
	}
	if item := component(t, page, "trend-sleep"); item.Text != "Sleep · Health access needed" {
		t.Errorf("unreadable metric = %+v", item)
	}
}

func checkPhoneNavigation(t *testing.T, page *wire.View) {
	t.Helper()
	for _, item := range page.Sections[0].Items {
		if item.Action != nil && item.Action.ID == "open:devices" && item.Action.Push != nil &&
			item.Action.Push.State == healthapi.StateForArea(healthapi.AreaDevices) {
			return
		}
	}
	t.Error("Phone sync selection page is unreachable")
}

func TestActivityOfflineSnapshotUsesOriginalDaysAndUnits(t *testing.T) {
	a := newActivity(t, testPhone, devices.NewMemoryTransport(devices.Device{ID: testPhone}))
	a.cached = testOfflineSummary
	page, err := a.Render(t.Context(), testRequest("en"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{"trend-steps": 0, "trend-sleep": 450, "trend-heart_rate": 67} {
		points := chartPoints(t, page, key)
		if !points[5].Missing || points[6].Missing || points[6].Value != want {
			t.Errorf("%s points = %+v", key, points)
		}
	}
	if item := component(t, page, "phone-status"); !strings.Contains(item.Text, "2026-12-23 15:20 UTC") {
		t.Errorf("snapshot status = %q", item.Text)
	}
}

func testOfflineSummary(_ context.Context, _ string, now time.Time) (CachedSummary, error) {
	return CachedSummary{
		AsOf: now.Add(-10 * time.Minute), TimeZone: "UTC", WindowDays: 1,
		Rows: json.RawMessage(`{"2026-12-22":{"steps":701},"2026-12-23":{"steps":0,"sleep":7.5,"heart_rate":{"average":67}}}`),
	}, nil
}

func TestActivityShowsSyncedWorkoutsWithoutSelectedPhone(t *testing.T) {
	a := newActivity(t, "", devices.NewMemoryTransport())
	today := calendarDate(testNow, time.UTC)
	saveWorkout(t, a.phone.WorkoutReceipts(), "run", "Running", today.Add(time.Hour), 30, newValue(0), newValue(132))
	saveWorkout(t, a.phone.WorkoutReceipts(), "walk", "Walking", today.Add(2*time.Hour), 20, nil, nil)
	saveWorkout(t, a.phone.WorkoutReceipts(), "cycle", "Cycling", today.AddDate(0, 0, -20), 40, nil, nil)
	saveWorkout(t, a.phone.WorkoutReceipts(), "old", "Swimming", today.AddDate(0, 0, -31), 40, nil, nil)

	req := testRequest("en")
	page, err := a.Render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	counts := chartPoints(t, page, "trend-workout-count")
	durations := chartPoints(t, page, "trend-workout-duration")
	if counts[6].Value != 2 || counts[6].Missing || !counts[5].Missing || durations[6].Value != 50 {
		t.Fatalf("synced workout totals = %+v, %+v", counts, durations)
	}
	items := page.Sections[1].Items
	if len(items) != 4 || items[3].Title != "Running" || items[3].Subtitle != "2026-12-23 · 30 min · 0 kcal · 132 bpm avg." ||
		items[2].Title != "Walking" || items[2].Subtitle != "2026-12-23 · 20 min" {
		t.Fatalf("synced workout rows = %+v", items)
	}
	req.State, req.Action, req.Values = page.State, actionRange, map[string]string{"days": "30"}
	result, err := a.Action(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	counts = chartPoints(t, result.View, "trend-workout-count")
	if len(counts) != 30 || counts[9].Missing || counts[9].Value != 1 || counts[29].Value != 2 ||
		len(result.View.Sections[1].Items) != 5 || result.View.Sections[1].Items[4].Title != "Cycling" {
		t.Errorf("30 day synced workouts = %+v", result.View)
	}
}

func newValue(value float64) *float64 { return &value }

func saveWorkout(t *testing.T, store *devices.Workouts, id, activity string, start time.Time, minutes int, energy, heart *float64) {
	t.Helper()
	report := devices.WorkoutReport{
		ID: id, Activity: activity, Start: start, End: start.Add(time.Duration(minutes) * time.Minute),
		Duration: float64(minutes * 60), Energy: energy, HeartRateAvg: heart,
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	// SubmitScheduled is the public write entry for a task the caller's
	// Manager already saved; it replaces the removed CommitScheduled.
	if _, err := store.SubmitScheduled(t.Context(), report, raw, devices.TaskID(id)); err != nil {
		t.Fatal(err)
	}
}

func TestActivityLocaleKeysAndPlaceholdersMatch(t *testing.T) {
	placeholder := regexp.MustCompile(`\{[a-z_]+\}`)
	base := messages["en"]
	for _, lang := range []string{"zh-Hans", "ja"} {
		keys := slices.Sorted(maps.Keys(messages[lang]))
		if !slices.Equal(keys, slices.Sorted(maps.Keys(base))) {
			t.Fatalf("%s keys differ from English", lang)
		}
		for key, en := range base {
			value := messages[lang][key]
			want := placeholder.FindAllString(en, -1)
			got := placeholder.FindAllString(value, -1)
			slices.Sort(want)
			slices.Sort(got)
			if value == "" || !slices.Equal(want, got) {
				t.Errorf("%s %s has inconsistent placeholders: %q and %q", lang, key, en, value)
			}
		}
	}
}
