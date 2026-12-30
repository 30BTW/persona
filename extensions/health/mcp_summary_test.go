package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

func TestHealthSummaryWindows(t *testing.T) {
	env := newX4Env(t)
	h := readHost(t, env)
	for _, tc := range []struct {
		args, window, first, last string
		days                      int
	}{
		{`{}`, "today", "2026-12-23", "2026-12-23", 1},
		{`{"window":"7d"}`, "7d", "2026-12-17", "2026-12-23", 7},
		{`{"window":"7d","days":3,"date":"2024-03-01"}`, "custom", "2024-02-28", "2024-03-01", 3},
		{`{"window":"today","days":30,"date":"2026-01-01"}`, "custom", "2025-12-03", "2026-01-01", 30},
	} {
		got := readTool(t, h, "health_summary", tc.args)
		if got["timezone"] != "UTC" || got["window"] != tc.window || got["days"] != float64(tc.days) || got["start_date"] != tc.first || got["end_date"] != tc.last {
			t.Fatal(got)
		}
		for _, area := range []string{"strength", "water", "protein", "phone"} {
			rows := got[area].(map[string]any)["daily"].([]any)
			if len(rows) != tc.days || rows[0].(map[string]any)["date"] != tc.first {
				t.Fatal(rows)
			}
		}
		phone := got["phone"].(map[string]any)
		if phone["status"] != "not_selected" || phone["selected"] != false {
			t.Fatal(phone)
		}
		checkNoPhoneData(t, phone)
	}
	for _, args := range []string{`{"window":"30d"}`, `{"window":"","days":2}`, `{"window":"week","days":7}`, `{"days":0}`, `{"days":31}`, `{"days":1.5}`, `{"days":"2"}`, `{"date":"2026-02-29"}`, `{"date":"2026-1-02"}`, `{"date":null}`, `{"include_live_phone":null}`, `{"include_live_phone":"false"}`, `{"device_id":"other"}`, `{"Days":2}`, `{"write":true}`} {
		err := h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: "health_summary", ConversationID: "health-thread", Args: wire.MCPToolArguments(args)}, nil)
		requireReadError(t, err, "invalid_params")
	}
}

func checkNoPhoneData(t *testing.T, phone map[string]any) {
	t.Helper()
	for _, row := range phone["daily"].([]any) {
		for _, key := range []string{"steps", "active_energy_kcal", "sleep_minutes", "average_heart_rate_bpm"} {
			if value, ok := row.(map[string]any)[key]; !ok || value != nil {
				t.Fatalf("expected explicit null for %s: %v", key, row)
			}
		}
	}
}

func TestHealthSummaryLocalCalendarAndIntake(t *testing.T) {
	env := newX4Env(t)
	// This local day lasts 23 hours. The final UTC instant belongs to tomorrow.
	start := time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC)
	for i, at := range []time.Time{start.Add(-time.Second), start, start.Add(23*time.Hour - time.Second), start.Add(23 * time.Hour)} {
		if _, _, err := env.store.AddEntry(t.Context(), intake.AddEntry{ID: intake.EntryID(string(rune('a' + i))), Kind: intake.KindWater, Amount: intake.AmountFromTenths(int64(i+1) * 1000), At: at}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.svc.currentIntake().SaveItems(t.Context(), 1, []intake.ItemID{intake.ItemWater}); err != nil {
		t.Fatal(err)
	}
	uploadWorkoutForReport(t, env, "Walking", start.Add(22*time.Hour), start.Add(23*time.Hour))
	h := exttest.StartWith(t, manifest, exttest.Serve(t, env.svc.program()), func(p *wire.InitializeParams) { initReadHost(p); p.Hub.Timezone = "America/Los_Angeles" })
	got := readTool(t, h, "health_summary", `{"date":"2026-03-08","days":3}`)
	water := got["water"].(map[string]any)
	protein := got["protein"].(map[string]any)
	if got["timezone"] != "America/Los_Angeles" || water["daily_goal"] != 2000.0 || water["enabled"] != true || water["total"] != 600.0 || water["recorded_days"] != 2.0 || water["daily_average"] != 300.0 || water["average_basis"] != "recorded_days" || water["daily"].([]any)[2].(map[string]any)["amount"] != 500.0 {
		t.Fatal(water)
	}
	if protein["enabled"] != false || protein["daily_goal"] != 60.0 || protein["total"] != nil || protein["daily_average"] != nil {
		t.Fatal(protein)
	}
	if got["devices_workouts"].(map[string]any)["count"] != 1.0 {
		t.Fatal(got)
	}
}

func TestHealthSummaryTrainingAndLinks(t *testing.T) {
	env := newX4Env(t)
	ex := strength.ExerciseID(x4CreateExercise(t, env))
	old := fixedNow.AddDate(0, 0, -10)
	confirmWorkoutForReport(t, env, old, []strength.DraftSet{{ExerciseID: ex, WeightKg: 50, Reps: 1, At: &old}})
	confirmWorkoutForReport(t, env, fixedNow, []strength.DraftSet{
		{ExerciseID: ex, WeightKg: 200, Reps: 10, Warmup: true},
		{ExerciseID: ex, WeightKg: 60, Reps: 1},
		{ExerciseID: ex, WeightKg: 50, Reps: 6},
	})
	if _, err := env.mem.AddSets(t.Context(), []strength.Set{
		{ID: "loose", ExerciseID: ex, At: fixedNow.Add(-2 * time.Hour), WeightKg: 10, Reps: 2},
		{ID: "warm", ExerciseID: ex, At: fixedNow, WeightKg: 150, Reps: 2, Warmup: true},
		{ID: "gone", ExerciseID: ex, At: fixedNow, WeightKg: 80, Reps: 1, DeletedAt: &fixedNow},
	}); err != nil {
		t.Fatal(err)
	}
	uploadWorkoutForReport(t, env, "Strength training", fixedNow.Add(-time.Hour), fixedNow.Add(time.Minute))
	h := readHost(t, env)
	got := readTool(t, h, "health_summary", `{"include_live_phone":false}`)
	training := got["strength"].(map[string]any)
	for _, row := range []map[string]any{training, training["daily"].([]any)[0].(map[string]any)} {
		if row["completed_workouts"] != 1.0 || row["working_sets"] != 3.0 || row["warmup_sets"] != 2.0 || row["direct_sets"] != 2.0 || row["total_working_volume"] != 380.0 || row["pr_count"] != 1.0 {
			t.Fatal(row)
		}
	}
	reports := got["devices_workouts"].(map[string]any)
	if reports["count"] != 1.0 || reports["linked_strength_workouts"] != 1.0 {
		t.Fatal(reports)
	}
	confirmWorkoutForReport(t, env, fixedNow, []strength.DraftSet{{ExerciseID: ex, WeightKg: 60, Reps: 1}})
	reports = readTool(t, h, "health_summary", "{}")["devices_workouts"].(map[string]any)
	if reports["linked_strength_workouts"] != 0.0 || reports["ambiguous_strength_workouts"] != 1.0 {
		t.Fatal(reports)
	}
}

type summaryTransport struct {
	*devices.MemoryTransport
	probes atomic.Int32
}

func (p *summaryTransport) ListDevices(ctx context.Context) ([]devices.Device, error) {
	p.probes.Add(1)
	return p.MemoryTransport.ListDevices(ctx)
}

func summaryDevice(t *testing.T, env *x4Env, transport devices.DeviceTransport) {
	t.Helper()
	d, err := devices.New(devices.Options{Store: env.devStore, Transport: transport, DeviceID: "phone-selected", Clock: env.svc.clock, InstallationID: x4Installation})
	if err != nil {
		t.Fatal(err)
	}
	env.svc.options.Devices = d
	env.svc.setDevices(d)
}

func TestHealthSummaryPhoneAndProtein(t *testing.T) {
	env := newX4Env(t)
	phone := devices.Device{ID: "phone-selected", ProtocolVersions: []int{devices.ProtocolVersion}}
	transport := &summaryTransport{MemoryTransport: devices.NewMemoryTransport(phone)}
	summaryDevice(t, env, transport)
	if _, _, err := env.svc.currentIntake().Log(t.Context(), intake.AddEntry{Kind: intake.KindProtein, Amount: intake.AmountFromTenths(125)}); err != nil {
		t.Fatal(err)
	}
	h := readHost(t, env)
	cached, records, _ := newOfflineCacheTest(t)
	handler := cached.compatHTTP()
	h.Answer("storage.records.get", records.get)
	before := readTool(t, h, "health_summary", "{}")["phone"].(map[string]any)
	if before["availability"] != "offline" || before["status"] != "unavailable" || before["selected"] != true {
		t.Fatal(before)
	}
	checkNoPhoneData(t, before)
	if local := readTool(t, h, "health_summary", `{"include_live_phone":false}`)["phone"].(map[string]any); local["status"] != "selected" || local["source"] != nil {
		t.Fatal(local)
	}
	enableOfflineCacheTest(t, handler)
	payload := `{"as_of":"2026-12-23T08:00:00Z","time_zone":"UTC","window_days":2,"metrics":["protein","steps","sleep","heart_rate"],"rows":{"2026-12-23":{"protein":32.5,"steps":0,"sleep":6.5,"heart_rate":{"average":65}},"2026-12-22":{"protein":0,"heart_rate":{"average":75}},"2026-12-21":{"protein":99}}}`
	if resp := uploadOfflineCacheTestSummary(t, handler, phone.ID, payload); resp.Code != 200 {
		t.Fatal(resp.Body.String())
	}
	high := records.high
	for _, args := range []string{`{"days":3,"include_live_phone":false}`, `{"days":3}`} {
		got := readTool(t, h, "health_summary", args)
		p := got["phone"].(map[string]any)
		row := p["daily"].([]any)[2].(map[string]any)
		if p["status"] != "offline_cached" || p["source"] != "offline_cache" || p["as_of"] != "2026-12-23T08:00:00Z" || row["steps"] != 0.0 || row["active_energy_kcal"] != nil || row["sleep_minutes"] != 390.0 || row["average_heart_rate_bpm"] != 65.0 {
			t.Fatal(p)
		}
		if p["total_steps"] != 0.0 || p["total_sleep_minutes"] != 390.0 || p["total_active_energy_kcal"] != nil || p["mean_daily_heart_rate_bpm"] != 70.0 || p["recorded_days"].(map[string]any)["heart_rate"] != 2.0 {
			t.Fatal(p)
		}
		protein := got["protein"].(map[string]any)
		remote := protein["phone"].(map[string]any)
		if protein["total"] != 12.5 || protein["source"] != "local" || !strings.Contains(protein["deduplication"].(string), "do_not_add") || remote["total"] != 32.5 || remote["daily_average"] != 16.25 || remote["as_of"] != p["as_of"] || remote["source"] != "offline_cache" {
			t.Fatal(protein)
		}
	}
	if transport.probes.Load() != 2 {
		t.Fatal("unexpected live probe count", transport.probes.Load())
	}
	phone.Online = true
	phone.Permission = devices.PermissionDenied
	transport.SetDevices([]devices.Device{phone})
	denied := readTool(t, h, "health_summary", "{}")
	if denied["phone"].(map[string]any)["status"] != "unauthorized" || denied["protein"].(map[string]any)["phone"].(map[string]any)["total"] != nil {
		t.Fatal(denied)
	}
	phone.Permission = devices.PermissionGranted
	transport.SetDevices([]devices.Device{phone})
	at := fixedNow.Add(-time.Hour)
	transport.AddSummaries(devices.Summary{Type: devices.TypeSteps, Start: at}, devices.Summary{Type: devices.TypeActiveEnergy, Start: at}, devices.Summary{Type: devices.TypeHeartRate, Start: at, Value: 72})
	transport.AddRecords(devices.Record{ID: "zero", Type: devices.TypeActiveEnergy, Start: at})
	live := readTool(t, h, "health_summary", "{}")
	p := live["phone"].(map[string]any)
	row := p["daily"].([]any)[0].(map[string]any)
	if p["total_active_energy_kcal"] != 0.0 || p["total_steps"] != nil {
		t.Fatal(p)
	}
	if p["status"] != "live" || row["steps"] != nil || row["active_energy_kcal"] != 0.0 || row["sleep_minutes"] != nil || row["average_heart_rate_bpm"] != 72.0 || live["protein"].(map[string]any)["phone"].(map[string]any)["total"] != 32.5 {
		t.Fatal(live)
	}
	phone.Online = false
	transport.SetDevices([]devices.Device{phone})
	env.svc.clock.(*healthtest.Clock).Set(fixedNow.Add(48 * time.Hour))
	stale := readTool(t, h, "health_summary", `{"date":"2026-12-23"}`)
	p = stale["phone"].(map[string]any)
	if p["status"] != "unavailable" || p["as_of"] != nil || stale["protein"].(map[string]any)["phone"].(map[string]any)["total"] != nil {
		t.Fatal(stale)
	}
	checkNoPhoneData(t, p)
	if records.high != high || len(transport.WriteRequests()) != 0 {
		t.Fatal("summary changed storage or phone")
	}
}

func TestHealthSummarySlowPhone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newX4Env(t)
		relay := slowHomeRelay{cancelled: make(chan struct{})}
		summaryDevice(t, env, devices.NewRelayTransport(relay))
		start := time.Now()
		result, err := env.svc.callHealthRead(t.Context(), wire.MCPToolCallParams{Contribution: "health_summary", Args: wire.MCPToolArguments(`{"window":"7d"}`)})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("summary with blocked relay and cancellation returned in %v", time.Since(start))
		if elapsed := time.Since(start); elapsed != homeDeviceBudget {
			t.Fatal(elapsed)
		}
		<-relay.cancelled
		synctest.Wait()
		var data struct {
			Phone struct {
				TimedOut bool `json:"timed_out"`
			}
			Days int
		}
		if err := json.Unmarshal([]byte(result.(wire.MCPToolCallResult).Text), &data); err != nil || !data.Phone.TimedOut || data.Days != 7 {
			t.Fatal(data, err)
		}
	})
}

func TestHealthSummaryDisabled(t *testing.T) {
	env := newX4Env(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, env.svc.program()), func(p *wire.InitializeParams) {
		initReadHost(p)
		p.Active[ext.MCPToolsNamespace] = []string{"health_context"}
	})
	requireReadError(t, h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: "health_summary", ConversationID: "health-thread"}, nil), wire.ErrorCodeNoContribution)
}

// A midnight DST gap must not repeat a date or drop the following day.
func TestHealthSummaryMidnightTransition(t *testing.T) {
	env := newX4Env(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, env.svc.program()), func(p *wire.InitializeParams) {
		initReadHost(p)
		p.Hub.Timezone = "America/Sao_Paulo"
	})
	got := readTool(t, h, "health_summary", `{"date":"2018-11-05","days":3}`)
	for _, area := range []string{"water", "strength", "phone"} {
		rows := got[area].(map[string]any)["daily"].([]any)
		if len(rows) != 3 || rows[1].(map[string]any)["date"] != "2018-11-04" || rows[2].(map[string]any)["date"] != "2018-11-05" {
			t.Fatal(area, rows)
		}
	}
}
