package main

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

const writeConversation = "health-thread"

func healthWriteHost(t *testing.T, env *x4Env, locale string) *exttest.Host {
	t.Helper()
	return exttest.StartWith(t, manifest, exttest.Serve(t, env.svc.program()), func(p *wire.InitializeParams) {
		initReadHost(p)
		p.Hub.Locale = locale
	})
}

func describeWrite(h *exttest.Host, name wire.MCPToolName, args string, result *wire.MCPToolDescribeResult) error {
	if result == nil {
		result = &wire.MCPToolDescribeResult{}
	}
	return h.Call("mcp_tools.describe", wire.MCPToolCallParams{
		Contribution: name, ConversationID: writeConversation, Args: wire.MCPToolArguments(args),
	}, result)
}

func doWrite(h *exttest.Host, name wire.MCPToolName, args string, request wire.MCPToolRequestID, result *wire.MCPToolCallResult) error {
	if result == nil {
		result = &wire.MCPToolCallResult{}
	}
	return h.Call("mcp_tools.do", wire.MCPToolDoParams{
		Contribution: name, ConversationID: writeConversation, Args: wire.MCPToolArguments(args), RequestID: request,
	}, result)
}

func writeSummary(t *testing.T, h *exttest.Host, name wire.MCPToolName, args string, fragments ...string) string {
	t.Helper()
	var result wire.MCPToolDescribeResult
	if err := describeWrite(h, name, args, &result); err != nil || result.ReadOnly || utf8.RuneCountInString(result.Summary) > 500 {
		t.Fatalf("describe %s: %+v, %v", name, result, err)
	}
	for _, fragment := range fragments {
		if !strings.Contains(result.Summary, fragment) {
			t.Fatalf("describe %s: %q missing %q", name, result.Summary, fragment)
		}
	}
	return result.Summary
}

func writePlanFixture(t *testing.T, env *x4Env, exercise strength.ExerciseID) strength.PlanID {
	t.Helper()
	draft := openPlanForReport(t, env, exercise, fixedNow)
	result, err := env.svc.currentStrength().Settle(t.Context(), strength.SettlementCommand{
		DraftID: draft, ExpectedRevision: 2, Action: strength.SettleSave, LegacyClientMsgID: "save-plan", At: fixedNow,
	})
	if err != nil || result.Receipt == nil || result.Receipt.PlanID == "" {
		t.Fatalf("plan fixture: %+v, %v", result, err)
	}
	return result.Receipt.PlanID
}

func TestHealthWriteProtocol(t *testing.T) {
	env := newX4Env(t)
	h := healthWriteHost(t, env, "en")
	for _, id := range []wire.MCPToolName{healthExerciseArchive, healthPlanUpdate, healthIntakeSettingsUpdate} {
		tool, ok := healthMCPTool(id)
		if !ok || tool.Access != wire.MCPToolAccessWrite || tool.Audience != wire.VisibleWriteAudienceOwnerInternal || tool.Agents {
			t.Fatalf("invalid manifest declaration for %s: %+v", id, tool)
		}
		requireReadError(t, h.Call("mcp_tools.call", wire.MCPToolCallParams{
			Contribution: id, ConversationID: writeConversation, Args: wire.MCPToolArguments(`{}`),
		}, nil), wire.ErrorCodeNoContribution)
		requireReadError(t, h.Call("mcp_tools.describe", wire.MCPToolCallParams{Contribution: id}, nil), wire.ErrorCodePermissionDenied)
		requireReadError(t, h.Call("mcp_tools.describe", wire.MCPToolCallParams{
			Contribution: id, ConversationID: " ",
		}, nil), wire.ErrorCodePermissionDenied)
		requireReadError(t, doWrite(h, id, `{}`, " ", nil), wire.ErrorCodePermissionDenied)
		requireReadError(t, h.Call("mcp_tools.do", wire.MCPToolDoParams{
			Contribution: id, RequestID: "approval",
		}, nil), wire.ErrorCodePermissionDenied)
		raw := fmt.Sprintf(`{"contribution":%q,"conversation_id":%q,"args":{}}`, id, writeConversation)
		_, err := env.svc.mcpNamespace()(t.Context(), "do", []byte(raw))
		requireReadError(t, err, wire.ErrorCodePermissionDenied)
	}
	if tools := readTool(t, h, "health_context", "{}")["read_tools"].(map[string]any); len(tools) != 6 {
		t.Fatalf("read tool list: %v", tools)
	}
	_, err := env.svc.mcpNamespace()(t.Context(), "describe", []byte(`{
		"contribution":"health_intake_settings_update","conversation_id":"health-thread",
		"args":{"water":{"goal_ml":2600,"goal_ml":2700}}
	}`))
	requireReadError(t, err, "invalid_params")
	x4AssertHomeInvalidations(t, h, "rejected writes", 0)

	disabled := newX4Env(t)
	disabledHost := exttest.StartWith(t, manifest, exttest.Serve(t, disabled.svc.program()), func(p *wire.InitializeParams) {
		initReadHost(p)
		p.Active[ext.MCPToolsNamespace] = []string{"health_context"}
	})
	args := `{"water":{"goal_ml":2750}}`
	requireReadError(t, describeWrite(disabledHost, healthIntakeSettingsUpdate, args, nil), wire.ErrorCodeNoContribution)
	requireReadError(t, doWrite(disabledHost, healthIntakeSettingsUpdate, args, "approval", nil), wire.ErrorCodeNoContribution)
	x4AssertHomeInvalidations(t, disabledHost, "disabled writes", 0)
}

func TestHealthWriteExerciseArchive(t *testing.T) {
	env := newX4Env(t)
	id := strength.ExerciseID(x4CreateExercise(t, env))
	confirmWorkoutForReport(t, env, fixedNow.AddDate(0, 0, -1), []strength.DraftSet{{ExerciseID: id, WeightKg: 50, Reps: 5}})
	workout := confirmWorkoutForReport(t, env, fixedNow, []strength.DraftSet{{ExerciseID: id, WeightKg: 60, Reps: 5}})
	h := healthWriteHost(t, env, "en")
	archive := fmt.Sprintf(`{"exercise_id":%q,"archived":true}`, id)
	restore := fmt.Sprintf(`{"exercise_id":%q,"archived":false}`, id)
	matchingExercises := `{"query":"Bench Press"}`
	summaryArgs := `{"window":"7d","include_live_phone":false}`
	workoutArgs := fmt.Sprintf(`{"workout_id":%q}`, workout)
	before := readTool(t, h, "health_summary", summaryArgs)["strength"].(map[string]any)
	report := readTool(t, h, "health_workouts", workoutArgs)
	matchesBefore := readTool(t, h, "health_catalog_search", matchingExercises)["exercises"].([]any)
	if before["pr_count"] != 1.0 || before["working_sets"] != 2.0 || report["found"] != true {
		t.Fatalf("history fixture: summary=%v, workout=%v", before, report)
	}
	for _, args := range []string{
		`{}`, fmt.Sprintf(`{"exercise_id":%q}`, id), fmt.Sprintf(`{"exercise_id":%q,"archived":null}`, id),
		fmt.Sprintf(`{"exercise_id":%q,"archived":false,"deleted_at":null}`, id),
	} {
		requireReadError(t, describeWrite(h, healthExerciseArchive, args, nil), "invalid_params")
		requireReadError(t, doWrite(h, healthExerciseArchive, args, "invalid", nil), "invalid_params")
	}
	if summary := writeSummary(t, h, healthExerciseArchive, archive, "Bench Press", "Past workouts", "personal records"); strings.Contains(summary, string(id)) {
		t.Fatalf("approval discloses exercise ID: %q", summary)
	}
	ex, err := env.mem.Exercise(t.Context(), id)
	if err != nil || ex == nil || ex.ArchivedAt != nil {
		t.Fatalf("describe changed the exercise: %+v, %v", ex, err)
	}
	x4AssertHomeInvalidations(t, h, "archive preview", 0)

	var result wire.MCPToolCallResult
	if err := doWrite(h, healthExerciseArchive, archive, "archive", &result); err != nil || !strings.Contains(result.Text, "archived") {
		t.Fatalf("archive result: %+v, %v", result, err)
	}
	if matches := readTool(t, h, "health_catalog_search", matchingExercises)["exercises"].([]any); len(matchesBefore) < 2 || len(matches) != len(matchesBefore)-1 || matches[0].(map[string]any)["source"] != "builtin" {
		t.Fatalf("archived personal exercise still selectable: %v", matches)
	}
	if after := readTool(t, h, "health_summary", summaryArgs)["strength"]; !reflect.DeepEqual(before, after) {
		t.Fatalf("archive changed seven-day summary: before=%v after=%v", before, after)
	}
	if after := readTool(t, h, "health_workouts", workoutArgs); !reflect.DeepEqual(report, after) {
		t.Fatalf("archive changed workout detail: before=%v after=%v", report, after)
	}
	if _, err := env.svc.currentStrength().CreateExercise(t.Context(), strength.ExerciseInput{Name: "bench press"}); !errors.Is(err, strength.ErrExerciseNameExists) {
		t.Fatalf("archive released the unique name: %v", err)
	}
	writeSummary(t, h, healthExerciseArchive, archive, "already hidden")
	if err := doWrite(h, healthExerciseArchive, archive, "archive-again", &result); err != nil || !strings.Contains(result.Text, "already") {
		t.Fatalf("archive no-op: %+v, %v", result, err)
	}
	x4AssertHomeInvalidations(t, h, "archive and no-op", 1)

	writeSummary(t, h, healthExerciseArchive, restore, "Restore", "Bench Press")
	if err := doWrite(h, healthExerciseArchive, restore, "restore", &result); err != nil || !strings.Contains(result.Text, "restored") {
		t.Fatalf("restore result: %+v, %v", result, err)
	}
	// A replay after a later restore must not apply the old archive again.
	if err := doWrite(h, healthExerciseArchive, archive, "archive", &result); err != nil {
		t.Fatal(err)
	}
	requireReadError(t, doWrite(h, healthExerciseArchive, restore, "archive", nil), "conflict")
	ex, err = env.mem.Exercise(t.Context(), id)
	if err != nil || ex == nil || ex.ArchivedAt != nil || ex.DeletedAt != nil {
		t.Fatalf("restored exercise: %+v, %v", ex, err)
	}
	if _, err := env.svc.currentStrength().DeleteExercise(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	requireReadError(t, describeWrite(h, healthExerciseArchive, restore, nil), "not_found")
	requireReadError(t, doWrite(h, healthExerciseArchive, restore, "restore-deleted", nil), "not_found")
	requireReadError(t, describeWrite(h, healthExerciseArchive, `{"exercise_id":"missing","archived":false}`, nil), "not_found")
	ex, err = env.mem.Exercise(t.Context(), id)
	sets, setErr := env.mem.ListSets(t.Context(), strength.SetFilter{ExerciseID: id})
	if err != nil || ex == nil || ex.DeletedAt == nil || setErr != nil || len(sets) != 2 || sets[0].DeletedAt == nil || sets[1].DeletedAt == nil {
		t.Fatalf("restore touched deleted data: exercise=%+v sets=%+v, %v, %v", ex, sets, err, setErr)
	}
	x4AssertHomeInvalidations(t, h, "archive and restore", 2)
}

func TestHealthWritePlanUpdate(t *testing.T) {
	env := newX4Env(t)
	ex := strength.ExerciseID(x4CreateExercise(t, env))
	id := writePlanFixture(t, env, ex)
	h := healthWriteHost(t, env, "en")
	planArgs := fmt.Sprintf(`{"plan_id":%q}`, id)
	replace := fmt.Sprintf(`{"plan_id":%q,"expected_revision":1,"day":"2026-12-24","entries":[{"exercise_id":%q,"sets":3,"reps":12}]}`, id, ex)
	alternate := fmt.Sprintf(`{"plan_id":%q,"expected_revision":1,"entries":[{"exercise_id":%q,"sets":2,"reps":9}]}`, id, ex)
	writeSummary(t, h, healthPlanUpdate, replace, "2026-12-23 → 2026-12-24", "Revision 1 → 2", "Entries 1 → 1, with 1 changed", "4×8 to 3×12")
	writeSummary(t, h, healthPlanUpdate, alternate, "2026-12-23 → 2026-12-23", "Revision 1 → 2")
	if revision := readTool(t, h, "health_plans", planArgs)["plan"].(map[string]any)["revision"]; revision != 1.0 {
		t.Fatalf("describe changed revision: %v", revision)
	}
	x4AssertHomeInvalidations(t, h, "plan previews", 0)

	var result wire.MCPToolCallResult
	if err := doWrite(h, healthPlanUpdate, replace, "plan-write", &result); err != nil || !strings.Contains(result.Text, "2026-12-24 at revision 2") {
		t.Fatalf("plan update: %+v, %v", result, err)
	}
	for _, err := range []error{
		describeWrite(h, healthPlanUpdate, alternate, nil),
		doWrite(h, healthPlanUpdate, alternate, "plan-competing-approval", nil),
	} {
		requireReadError(t, err, "conflict")
		if !strings.Contains(err.Error(), "revision conflict") || !strings.Contains(err.Error(), "health_plans") {
			t.Fatalf("plan conflict should explain how to refresh: %v", err)
		}
	}
	detail := readTool(t, h, "health_plans", planArgs)
	header := detail["plan"].(map[string]any)
	entry := detail["entries"].([]any)[0].(map[string]any)
	if header["revision"] != 2.0 || header["day"] != "2026-12-24" || entry["sets"] != 3.0 || entry["reps"] != 12.0 {
		t.Fatal(detail)
	}
	unchanged := fmt.Sprintf(`{"plan_id":%q,"expected_revision":2,"entries":[{"exercise_id":%q,"sets":3,"reps":12}]}`, id, ex)
	writeSummary(t, h, healthPlanUpdate, unchanged, "already match")
	if err := doWrite(h, healthPlanUpdate, unchanged, "plan-unchanged", &result); err != nil || !strings.Contains(result.Text, "already matches") {
		t.Fatalf("plan no-op: %+v, %v", result, err)
	}
	x4AssertHomeInvalidations(t, h, "plan update and no-op", 1)

	next := fmt.Sprintf(`{"plan_id":%q,"expected_revision":2,"entries":[{"exercise_id":%q,"sets":50,"reps":1000}]}`, id, ex)
	writeSummary(t, h, healthPlanUpdate, next, "2026-12-24 → 2026-12-24", "Revision 2 → 3")
	if _, err := env.svc.currentStrength().SetExerciseArchived(t.Context(), ex, true); err != nil {
		t.Fatal(err)
	}
	requireReadError(t, doWrite(h, healthPlanUpdate, next, "plan-archived-exercise", nil), "invalid_params")
	requireReadError(t, describeWrite(h, healthPlanUpdate, next, nil), "invalid_params")
	if _, err := env.svc.currentStrength().DeleteExercise(t.Context(), ex); err != nil {
		t.Fatal(err)
	}
	requireReadError(t, doWrite(h, healthPlanUpdate, next, "plan-deleted-exercise", nil), "invalid_params")
	if revision := readTool(t, h, "health_plans", planArgs)["plan"].(map[string]any)["revision"]; revision != 2.0 {
		t.Fatalf("invalid exercise changed revision: %v", revision)
	}
	x4AssertHomeInvalidations(t, h, "rejected plan update", 1)
}

func TestHealthWritePlanArguments(t *testing.T) {
	env := newX4Env(t)
	ex := strength.ExerciseID(x4CreateExercise(t, env))
	id := writePlanFixture(t, env, ex)
	h := healthWriteHost(t, env, "en")
	row := fmt.Sprintf(`{"exercise_id":%q,"sets":2,"reps":8}`, ex)
	template := `{"plan_id":%q,"expected_revision":1,"entries":%s}`
	for _, args := range []string{
		fmt.Sprintf(`{"plan_id":%q,"entries":[%s]}`, id, row),
		fmt.Sprintf(`{"plan_id":%q,"expected_revision":0,"entries":[%s]}`, id, row),
		fmt.Sprintf(`{"plan_id":%q,"expected_revision":1.5,"entries":[%s]}`, id, row),
		fmt.Sprintf(`{"plan_id":%q,"expected_revision":1,"day":"2026-02-30","entries":[%s]}`, id, row),
		fmt.Sprintf(`{"plan_id":%q,"expected_revision":1,"day":null,"entries":[%s]}`, id, row),
		fmt.Sprintf(template, id, `[]`),
		fmt.Sprintf(template, id, `[null]`),
		fmt.Sprintf(template, id, `[`+strings.Repeat(row+",", 40)+row+`]`),
		fmt.Sprintf(template, id, `[`+strings.Replace(row, `"sets":2`, `"sets":51`, 1)+`]`),
		fmt.Sprintf(template, id, `[`+strings.Replace(row, `"reps":8`, `"reps":1001`, 1)+`]`),
		fmt.Sprintf(template, id, `[`+strings.Replace(row, `"reps"`, `"Reps"`, 1)+`]`),
		fmt.Sprintf(template, id, `[`+strings.Replace(row, `"reps":8`, `"reps":8,"weight":10`, 1)+`]`),
		fmt.Sprintf(template, id, `[{"exercise_id":"not-a-personal-exercise","sets":2,"reps":8}]`),
	} {
		requireReadError(t, describeWrite(h, healthPlanUpdate, args, nil), "invalid_params")
		requireReadError(t, doWrite(h, healthPlanUpdate, args, "invalid-plan", nil), "invalid_params")
	}
	missing := fmt.Sprintf(template, "missing-plan", "["+row+"]")
	requireReadError(t, describeWrite(h, healthPlanUpdate, missing, nil), "not_found")
	requireReadError(t, doWrite(h, healthPlanUpdate, missing, "missing-plan", nil), "not_found")
	x4AssertHomeInvalidations(t, h, "invalid plan arguments", 0)
}

func TestHealthWriteIntakeSettings(t *testing.T) {
	env := newX4Env(t)
	in := env.svc.currentIntake()
	items, err := in.SaveItems(t.Context(), 1, []intake.ItemID{intake.ItemWater})
	if err != nil {
		t.Fatal(err)
	}
	h := healthWriteHost(t, env, "en")
	args := `{"water":{"goal_ml":6000,"cup_ml":50,"remind":true,"start":"08:00","end":"20:30","interval_minutes":5,"weekends":false,"stop_when_done":false},"protein":{"goal_g":300}}`
	writeSummary(t, h, healthIntakeSettingsUpdate, args, "2000 → 6000", "250 → 50", "60 → 300", "off → on",
		"09:00 → 08:00", "21:00 → 20:30", "60 → 5", "Weekends on → off", "Stop at goal on → off")
	if current, err := env.store.LoadSettings(t.Context()); err != nil || current != intake.DefaultSettings() {
		t.Fatalf("describe changed settings: %+v, %v", current, err)
	}
	x4AssertHomeInvalidations(t, h, "intake preview", 0)
	var result wire.MCPToolCallResult
	if err := doWrite(h, healthIntakeSettingsUpdate, args, "intake-save", &result); err != nil || !strings.Contains(result.Text, "saved") {
		t.Fatalf("intake update: %+v, %v", result, err)
	}
	saved := readTool(t, h, "health_intake_settings", "{}")
	water := saved["water"].(map[string]any)
	protein := saved["protein"].(map[string]any)
	if water["goal_ml"] != 6000.0 || water["cup_ml"] != 50.0 || water["remind"] != true ||
		water["start"] != "08:00" || water["end"] != "20:30" || water["interval_minutes"] != 5.0 ||
		water["weekends"] != false || water["stop_when_done"] != false || protein["goal_g"] != 300.0 ||
		saved["protein_enabled"] != false || saved["water_enabled"] != true {
		t.Fatal(saved)
	}
	if after, err := in.Items(t.Context()); err != nil || !reflect.DeepEqual(after, items) {
		t.Fatalf("settings patch touched enabled items: %+v, %v", after, err)
	}
	if plan, err := in.ReminderPlan(t.Context(), fixedNow); err != nil || plan.Reason == "off" {
		t.Fatalf("reminder schedule is off after enabling: %+v, %v", plan, err)
	}
	writeSummary(t, h, healthIntakeSettingsUpdate, args, "already match")
	if err := doWrite(h, healthIntakeSettingsUpdate, args, "intake-no-op", &result); err != nil || !strings.Contains(result.Text, "already match") {
		t.Fatalf("intake no-op: %+v, %v", result, err)
	}
	x4AssertHomeInvalidations(t, h, "intake change and no-op", 1)

	partial := `{"water":{"remind":false}}`
	writeSummary(t, h, healthIntakeSettingsUpdate, partial, "on → off")
	if err := doWrite(h, healthIntakeSettingsUpdate, partial, "intake-disable", nil); err != nil {
		t.Fatal(err)
	}
	if current, err := env.store.LoadSettings(t.Context()); err != nil || current.Water.Remind || current.Water.Goal != 6000 || current.Protein.Goal != 300 {
		t.Fatalf("partial update: %+v, %v", current, err)
	}
	x4AssertHomeInvalidations(t, h, "intake partial update", 2)
}

func TestHealthWriteIntakeArguments(t *testing.T) {
	env := newX4Env(t)
	h := healthWriteHost(t, env, "en")
	for _, args := range []string{
		`{}`, `{"water":{}}`, `{"protein":null}`, `{"water":{"goal_ml":null}}`,
		`{"water":{"Goal_ml":2000}}`, `{"water":{"enabled":true}}`, `{"protein_enabled":true}`,
		`{"water":{"goal_ml":499}}`, `{"water":{"goal_ml":6001}}`, `{"water":{"cup_ml":49}}`, `{"water":{"cup_ml":1001}}`,
		`{"water":{"interval_minutes":4}}`, `{"water":{"interval_minutes":241}}`, `{"protein":{"goal_g":9}}`, `{"protein":{"goal_g":301}}`,
		`{"water":{"start":"9:00"}}`, `{"water":{"start":"21:00"}}`, `{"water":{"end":"08:59"}}`, `{"water":{"end":"24:00"}}`,
	} {
		requireReadError(t, describeWrite(h, healthIntakeSettingsUpdate, args, nil), "invalid_params")
		requireReadError(t, doWrite(h, healthIntakeSettingsUpdate, args, "invalid-intake", nil), "invalid_params")
	}
	for _, args := range []string{
		`{"water":{"goal_ml":500,"cup_ml":50,"interval_minutes":5},"protein":{"goal_g":10}}`,
		`{"water":{"goal_ml":6000,"cup_ml":1000,"interval_minutes":240},"protein":{"goal_g":300}}`,
	} {
		writeSummary(t, h, healthIntakeSettingsUpdate, args, "Save these intake settings")
	}
	if current, err := env.store.LoadSettings(t.Context()); err != nil || current != intake.DefaultSettings() {
		t.Fatalf("invalid or preview request changed settings: %+v, %v", current, err)
	}
	x4AssertHomeInvalidations(t, h, "invalid intake arguments", 0)
}

func TestHealthWriteApprovalLocales(t *testing.T) {
	for _, tc := range []struct{ locale, archive, plan, intake string }{
		{"en", "Archive", "Update the training plan", "Water goal"},
		{"zh-Hans", "归档", "更新训练计划", "饮水目标"},
		{"ja", "アーカイブ", "計画を更新", "水分目標"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			env := newX4Env(t)
			ex := strength.ExerciseID(x4CreateExercise(t, env))
			id := writePlanFixture(t, env, ex)
			h := healthWriteHost(t, env, tc.locale)
			writeSummary(t, h, healthExerciseArchive, fmt.Sprintf(`{"exercise_id":%q,"archived":true}`, ex), tc.archive, "Bench Press")
			writeSummary(t, h, healthPlanUpdate, fmt.Sprintf(`{"plan_id":%q,"expected_revision":1,"entries":[{"exercise_id":%q,"sets":2,"reps":5}]}`, id, ex), tc.plan, "1 → 2")
			writeSummary(t, h, healthIntakeSettingsUpdate, `{"water":{"goal_ml":3000}}`, tc.intake, "2000 → 3000")
			for key := range messages["en"] {
				if strings.HasPrefix(key, "mcp.write.") && messages[tc.locale][key] == "" {
					t.Errorf("missing %s message %s", tc.locale, key)
				}
			}
			x4AssertHomeInvalidations(t, h, "localized previews", 0)
		})
	}
}
