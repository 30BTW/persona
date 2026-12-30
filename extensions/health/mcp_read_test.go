package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func initReadHost(p *wire.InitializeParams) {
	p.Hub.OwnerRef = "owner-test"
	p.Hub.InstallationRef = x4Installation
}

func readHost(t *testing.T, env *x4Env) *exttest.Host {
	t.Helper()
	host := exttest.StartWith(t, manifest, exttest.Serve(t, env.svc.program()), initReadHost)
	t.Cleanup(func() { x4AssertHomeInvalidations(t, host, "read tools", 0) })
	return host
}

func readTool(t *testing.T, h *exttest.Host, name, args string) map[string]any {
	t.Helper()
	var result wire.MCPToolCallResult
	err := h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(name), ConversationID: "health-thread", Args: wire.MCPToolArguments(args)}, &result)
	if err != nil {
		t.Fatalf("%s(%s): %v", name, args, err)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(result.Text), &value); err != nil {
		t.Fatalf("%s: %v (%q)", name, err, result.Text)
	}
	return value
}

func requireReadError(t *testing.T, err error, code string) {
	t.Helper()
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != code {
		t.Fatalf("want %q, got %v", code, err)
	}
}

func TestHealthReadProtocol(t *testing.T) {
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, Program()))
	env := newX4Env(t)
	h := readHost(t, env)
	requireReadError(t, h.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: homeUI, ConversationID: "health-thread",
	}, nil), wire.ErrorCodeNoContribution)
	for _, tc := range []struct {
		id   wire.MCPToolName
		args string
	}{
		{"health_context", `{"device_id":"other"}`}, {"health_intake_settings", `{"remind":true}`},
		{"health_workouts", `{"workout_id":""}`}, {"health_workouts", `{"limit":0}`}, {"health_workouts", `{"limit":51}`},
		{"health_workouts", `{"start_date":"2026-02-29"}`}, {"health_workouts", `{"start_date":"2026-03-01","end_date":"2026-02-28"}`},
		{"health_workouts", `{"workout_id":"abc","exercise_id":"abc"}`}, {"health_workouts", `{"cursor":"bogus"}`},
		{"health_catalog_search", `{"include_archived":null}`}, {"health_catalog_search", `{"include_archived":"true"}`},
		{"health_catalog_search", `{"Query":"x"}`}, {"health_catalog_search", `{"query":"  "}`},
		{"health_plans", `{"plan_id":null}`}, {"health_plans", `{"plan_id":"x","revision":1}`},
	} {
		err := h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: tc.id, ConversationID: "health-thread", Args: wire.MCPToolArguments(tc.args)}, nil)
		requireReadError(t, err, "invalid_params")
	}
	for _, tool := range about.Contributes.McpTools {
		if tool.Access != wire.MCPToolAccessRead {
			continue
		}
		requireReadError(t, h.Call("mcp_tools.describe", wire.MCPToolCallParams{Contribution: tool.ID, ConversationID: "health-thread"}, nil), wire.ErrorCodeNoContribution)
		requireReadError(t, h.Call("mcp_tools.do", wire.MCPToolDoParams{Contribution: tool.ID, ConversationID: "health-thread", RequestID: "approved"}, nil), wire.ErrorCodeNoContribution)
	}
	_, err := env.svc.mcpNamespace()(t.Context(), "call", json.RawMessage(`{"contribution":"health_plans","args":{"plan_id":"a","plan_id":"b"}}`))
	requireReadError(t, err, "invalid_params")
}

func TestHealthReadSettingsAndSwitches(t *testing.T) {
	env := newX4Env(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, env.svc.program()), func(p *wire.InitializeParams) {
		initReadHost(p)
		p.Active[ext.MCPToolsNamespace] = []string{"health_context", "health_intake_settings"}
	})
	requireReadError(t, h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: "health_plans", ConversationID: "health-thread"}, nil), wire.ErrorCodeNoContribution)
	result := readTool(t, h, "health_context", "{}")
	if result["phone"].(map[string]any)["availability"] != "no_device" || result["strength_enabled"] != true || result["protein_enabled"] != true || len(result["read_tools"].(map[string]any)) != 2 || !strings.Contains(result["guidance"].(string), "strength") {
		t.Fatal(result)
	}
	settings := intake.DefaultSettings()
	settings.Water.Remind = true
	settings.Water.Goal = 2500
	settings.Water.Cup = 300
	settings.Water.Interval = 35
	settings.Protein.Goal = 85
	if err := env.store.SaveSettings(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.currentIntake().SaveItems(t.Context(), 1, []intake.ItemID{intake.ItemWater}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"health_intake_settings", "health_context"} {
		result = readTool(t, h, id, "{}")
		water := result["water"].(map[string]any)
		if result["water_enabled"] != true || result["protein_enabled"] != false || water["goal_ml"] != 2500.0 || water["cup_ml"] != 300.0 || water["remind"] != true || water["start"] != "09:00" || water["end"] != "21:00" || water["interval_minutes"] != 35.0 || result["protein"].(map[string]any)["goal_g"] != 85.0 {
			t.Fatal(result)
		}
	}
	if result["strength_enabled"] != false {
		t.Fatal(result)
	}
	x4AssertHomeInvalidations(t, h, "settings", 0)
}

func TestHealthReadPhoneAndOfflineTime(t *testing.T) {
	env := newX4Env(t)
	phone := devices.Device{ID: "selected", Name: "Personal phone", SnapshotAt: fixedNow.Add(-time.Minute)}
	transport := devices.NewMemoryTransport(phone, devices.Device{ID: "unrelated"})
	d, err := devices.New(devices.Options{Store: env.devStore, Transport: transport, DeviceID: phone.ID, InstallationID: x4Installation})
	if err != nil {
		t.Fatal(err)
	}
	env.svc.options.Devices = d
	h := readHost(t, env)
	cached, records, _ := newOfflineCacheTest(t)
	handler := cached.compatHTTP()
	enableOfflineCacheTest(t, handler)
	for _, id := range []string{"unrelated", "selected"} {
		before := records.high
		h.Answer("storage.records.get", records.get)
		got := readTool(t, h, "health_context", "{}")["phone"].(map[string]any)
		if got["availability"] != "offline" || got["selected_id"] != "selected" || got["offline_summary_status"] != "none" || records.high != before {
			t.Fatal(got)
		}
		if resp := uploadOfflineCacheTestSummary(t, handler, id, offlineCacheTestSummary(fixedNow, 0)); resp.Code != 200 {
			t.Fatal(resp.Body.String())
		}
	}
	got := readTool(t, h, "health_context", "{}")["phone"].(map[string]any)
	if got["offline_summary_at"] != fixedNow.Format(time.RFC3339) || got["snapshot_at"] != phone.SnapshotAt.Format(time.RFC3339) {
		t.Fatal(got)
	}
	phone.Online = true
	phone.Permission = devices.PermissionGranted
	phone.ProtocolVersions = []int{devices.ProtocolVersion}
	transport.SetDevices([]devices.Device{phone})
	got = readTool(t, h, "health_context", "{}")["phone"].(map[string]any)
	if got["availability"] != "ready" || len(transport.WriteRequests()) != 0 {
		t.Fatal(got)
	}
}

func TestHealthReadCatalogAndArchive(t *testing.T) {
	env := newX4Env(t)
	id := strength.ExerciseID(x4CreateExercise(t, env))
	h := readHost(t, env)
	search := func(args string) []any { return readTool(t, h, "health_catalog_search", args)["exercises"].([]any) }
	args := `{"query":"bench press","muscle":"chest"}`
	rows := search(args)
	if len(rows) < 2 || rows[0].(map[string]any)["exercise_id"] != string(id) || rows[0].(map[string]any)["archived"] != false || rows[1].(map[string]any)["source"] != "builtin" || rows[1].(map[string]any)["exercise_id"] != nil {
		t.Fatal(rows)
	}
	if _, err := env.mem.SetExerciseArchived(t.Context(), id, true, fixedNow); err != nil {
		t.Fatal(err)
	}
	if n := len(search(args)); n != len(rows)-1 {
		t.Fatal(n)
	}
	archived := search(`{"query":"bench press","muscle":"chest","include_archived":true}`)
	if len(archived) != len(rows) || archived[0].(map[string]any)["archived"] != true {
		t.Fatal(archived)
	}
	if len(search(`{"query":"bench press","muscle":"calves"}`)) != 0 {
		t.Fatal("muscle ignored")
	}
	if _, err := env.mem.DeleteExercise(t.Context(), id, fixedNow); err != nil {
		t.Fatal(err)
	}
	if n := len(search(`{"query":"bench press","muscle":"chest","include_archived":true}`)); n != len(rows)-1 {
		t.Fatal(n)
	}
}

func TestHealthReadWorkouts(t *testing.T) {
	env := newX4Env(t)
	ex := strength.ExerciseID(x4CreateExercise(t, env))
	old := fixedNow.AddDate(0, 0, -1)
	first := confirmWorkoutForReport(t, env, old, []strength.DraftSet{{ExerciseID: ex, WeightKg: 20, Reps: 3, At: &old}})
	id := confirmWorkoutForReport(t, env, fixedNow, []strength.DraftSet{
		{ExerciseID: ex, WeightKg: 100, Reps: 10, Warmup: true},
		{ExerciseID: ex, WeightKg: 60, Reps: 1},
		{ExerciseID: ex, WeightKg: 50, Reps: 6},
		{ExerciseID: ex, WeightKg: 0, Reps: 5},
	})
	uploadWorkoutForReport(t, env, "Strength training", fixedNow.Add(-time.Hour), fixedNow.Add(time.Minute))
	h := readHost(t, env)
	filter := fmt.Sprintf(`"limit":1,"start_date":"2026-12-22","end_date":"2026-12-23","exercise_id":%q,"query":"BENCH"`, ex)
	result := readTool(t, h, "health_workouts", "{"+filter+"}")
	rows := result["workouts"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["workout_id"] != string(id) {
		t.Fatal(result)
	}
	cursor := result["next_cursor"].(string)
	result = readTool(t, h, "health_workouts", fmt.Sprintf(`{%s,"cursor":%q}`, filter, cursor))
	rows = result["workouts"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["workout_id"] != string(first) || result["next_cursor"] != nil {
		t.Fatal(result)
	}
	for _, args := range []string{`{"query":"squat"}`, `{"exercise_id":"other"}`, `{"end_date":"2026-12-21"}`, `{"start_date":"2026-12-24"}`} {
		if len(readTool(t, h, "health_workouts", args)["workouts"].([]any)) != 0 {
			t.Fatal(args)
		}
	}
	detail := readTool(t, h, "health_workouts", fmt.Sprintf(`{"workout_id":%q}`, id))
	workout := detail["workout"].(map[string]any)
	sets := workout["sets"].([]any)
	if len(sets) != 4 || workout["working_sets"] != 3.0 || workout["warmup_sets"] != 1.0 || workout["volume_kg"] != 360.0 || sets[0].(map[string]any)["estimated_1rm_kg"] != nil || sets[1].(map[string]any)["estimated_1rm_kg"] != 60.0 || sets[2].(map[string]any)["estimated_1rm_kg"] != 60.0 || sets[3].(map[string]any)["weight_kg"] != 0.0 {
		t.Fatal(workout)
	}
	links := detail["phone_workouts"].([]any)
	if detail["phone_link_status"] != "linked" || len(links) != 1 || links[0].(map[string]any)["device_workout_id"] != deviceWorkoutReportID || links[0].(map[string]any)["active_energy_kcal"] != 210.0 {
		t.Fatal(detail)
	}
	confirmWorkoutForReport(t, env, fixedNow, []strength.DraftSet{{ExerciseID: ex, WeightKg: 60, Reps: 1}})
	detail = readTool(t, h, "health_workouts", fmt.Sprintf(`{"workout_id":%q}`, id))
	if detail["phone_link_status"] != "ambiguous" || len(detail["phone_workouts"].([]any)) != 0 {
		t.Fatal(detail)
	}
}

func TestHealthReadPlansAndEmptyHistory(t *testing.T) {
	env := newX4Env(t)
	ex := strength.ExerciseID(x4CreateExercise(t, env))
	h := readHost(t, env)
	if len(readTool(t, h, "health_plans", "{}")["plans"].([]any)) != 0 || len(readTool(t, h, "health_workouts", "{}")["workouts"].([]any)) != 0 {
		t.Fatal("expected empty lists")
	}
	if readTool(t, h, "health_plans", `{"plan_id":"missing"}`)["found"] != false || readTool(t, h, "health_workouts", `{"workout_id":"missing"}`)["found"] != false {
		t.Fatal("missing detail")
	}
	draft := openPlanForReport(t, env, ex, fixedNow)
	result, err := env.svc.currentStrength().Settle(t.Context(), strength.SettlementCommand{DraftID: draft, ExpectedRevision: 2, Action: strength.SettleSave, LegacyClientMsgID: "save-plan", At: fixedNow})
	if err != nil || result.Receipt == nil {
		t.Fatalf("%+v %v", result, err)
	}
	id := result.Receipt.PlanID
	plans := readTool(t, h, "health_plans", "{}")["plans"].([]any)
	if len(plans) != 1 || plans[0].(map[string]any)["plan_id"] != string(id) {
		t.Fatal(plans)
	}
	args := fmt.Sprintf(`{"plan_id":%q}`, id)
	detail := readTool(t, h, "health_plans", args)
	header := detail["plan"].(map[string]any)
	row := detail["entries"].([]any)[0].(map[string]any)
	if _, ok := row["target_weight_kg"]; !ok || row["target_weight_kg"] != nil || row["last_working_weight_kg"] != nil || row["sets"] != 4.0 || row["reps"] != 8.0 || row["name"] != "Bench Press" || header["revision"] != 1.0 || header["updated_at"] != fixedNow.Format(time.RFC3339) {
		t.Fatal(detail)
	}
	confirmWorkoutForReport(t, env, fixedNow, []strength.DraftSet{{ExerciseID: ex, WeightKg: 0, Reps: 3}, {ExerciseID: ex, WeightKg: 90, Reps: 2, Warmup: true}})
	row = readTool(t, h, "health_plans", args)["entries"].([]any)[0].(map[string]any)
	if row["last_working_weight_kg"] != 0.0 || row["target_weight_kg"] != nil {
		t.Fatal(row)
	}
}

// Use the production record adapters with an empty store. Fail on any
// attempt to obtain a write ticket or commit, including default repairs.
func TestHealthReadsDoNotWriteRecords(t *testing.T) {
	svc := newService(Options{Clock: fixedNowClock{}})
	h := exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), initReadHost)
	records := &offlineCacheTestRecords{rows: map[string]wire.StorageRecord{}}
	h.Answer("storage.records.get", records.get)
	h.Answer("storage.records.scan", records.scan)
	unexpected := func(json.RawMessage) (any, error) {
		t.Error("unexpected storage write")
		return nil, errors.New("read-only store")
	}
	h.Answer("storage.request", unexpected)
	h.Answer("storage.records.commit", unexpected)
	for _, tool := range about.Contributes.McpTools {
		if tool.Access == wire.MCPToolAccessRead {
			readTool(t, h, string(tool.ID), "{}")
		}
	}
	x4AssertHomeInvalidations(t, h, "empty storage", 0)
}
