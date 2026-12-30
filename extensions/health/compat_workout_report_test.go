package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

const deviceWorkoutReportID = "00000000-0000-4000-8000-00000000002a"

// TestCompatWorkoutReportRestoresStrengthContext covers the legacy report
// contract on the claimed plugin endpoint: every set, the previous session,
// PR flags, best values and the matching day plan all reach the prompt.
func TestCompatWorkoutReportRestoresStrengthContext(t *testing.T) {
	env := newX4Env(t)
	exerciseID := x4CreateExercise(t, env)
	ctx := context.Background()

	exercises, err := env.svc.currentStrength().Exercises(ctx, false)
	if err != nil || len(exercises) != 1 {
		t.Fatalf("exercises = %+v err=%v", exercises, err)
	}
	name := exercises[0].Name

	// Previous day's session with a baseline best.
	priorAt := fixedNow.AddDate(0, 0, -1)
	if _, err := env.mem.AddSets(ctx, []strength.Set{{
		ID: "set-report-prior", ExerciseID: strength.ExerciseID(exerciseID),
		WeightKg: 50, Reps: 8, At: priorAt, WorkoutID: "workout-prior",
	}}); err != nil {
		t.Fatal(err)
	}

	// Matching open plan draft for the workout's local day.
	planDay := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	st := env.svc.currentStrength()
	planDraft, err := st.CreateDraft(ctx, strength.DraftPlan, &planDay)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveDraft(ctx, planDraft.ID, planDraft.Revision, strength.DraftBody{
		PlanEntries: []strength.PlanEntry{{ExerciseID: strength.ExerciseID(exerciseID), Sets: 4, Reps: 8}},
	}); err != nil {
		t.Fatal(err)
	}

	// Today's workout with three working sets of differing weights/reps.
	code, body, raw := x4Post(t, env.svc, compatToolsStrengthPath, x4ToolBody("draft", map[string]any{
		"sets": []map[string]any{
			{"exercise": exerciseID, "weight": 60, "reps": 8},
			{"exercise": exerciseID, "weight": 65, "reps": 5},
			{"exercise": exerciseID, "weight": 40, "reps": 12},
		},
	}, "conv-report-context"))
	if code != 200 || body["ok"] != true {
		t.Fatalf("draft code=%d body=%s", code, raw)
	}
	draftView, _ := body["draft"].(map[string]any)
	draftID, _ := draftView["draft_id"].(string)
	cardID, _ := draftView["card_id"].(string)
	if draftID == "" || cardID == "" {
		t.Fatalf("draft view = %#v", draftView)
	}
	code, settled := x4CardAction(t, env.svc, map[string]any{
		"card_id": cardID, "conversation_id": "conv-report-context",
		"action": "save", "version": 1, "client_msg_id": "cmd-report-context",
		"declared": true, "locale": "en",
	})
	if code != 200 || settled["outcome"] != "done" {
		t.Fatalf("settle code=%d body=%#v", code, settled)
	}
	workoutID, _ := settled["receipt"].(map[string]any)["workout_id"].(string)
	if workoutID == "" {
		t.Fatalf("no workout id: %#v", settled)
	}

	code, reportBody, raw := x4Post(t, env.svc, compatWorkoutReportPath,
		`{"workout_id":"`+workoutID+`","locale":"en"}`)
	if code != 200 || reportBody["found"] != true {
		t.Fatalf("report code=%d body=%s", code, raw)
	}
	prompt, _ := reportBody["prompt"].(string)
	for _, want := range []string{
		workoutID,
		`"day":"2026-12-22"`,
		`"weight":50,"reps":8`,
		`"exercise":"` + name + `"`,
		`"record":true`,
		`"record":false`,
		`"best":{"e1rm":63.33333333333333,"weight":50}`,
		`"exercise":"` + name + `","sets":4,"reps":8`,
		string(planDraft.ID),
		"which prescribed parts were completed",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q\nprompt:\n%s", want, prompt)
		}
	}
	if reportBody["start_day"] != "2026-12-23" {
		t.Fatalf("start_day = %v", reportBody["start_day"])
	}

	// The body locale selects the report language.
	code, jaBody, raw := x4Post(t, env.svc, compatWorkoutReportPath,
		`{"workout_id":"`+workoutID+`","locale":"ja"}`)
	if code != 200 {
		t.Fatalf("ja report code=%d body=%s", code, raw)
	}
	if jaPrompt, _ := jaBody["prompt"].(string); !strings.Contains(jaPrompt, "Japanese") {
		t.Fatalf("ja prompt = %q", jaPrompt)
	}
}

func TestCompatWorkoutReportLinksPhoneStrengthWorkout(t *testing.T) {
	env := newX4Env(t)
	exerciseID := strength.ExerciseID(x4CreateExercise(t, env))
	start, end := fixedNow.Add(-time.Hour), fixedNow
	uploadWorkoutForReport(t, env, "Strength training", start, end)
	if _, err := env.mem.AddSets(t.Context(), []strength.Set{{
		ID: "set-prior-single", ExerciseID: exerciseID, At: start.Add(-time.Hour), WorkoutID: "prior-workout",
		WeightKg: 100, Reps: 1,
	}}); err != nil {
		t.Fatal(err)
	}
	warmupAt, workAt := start.Add(10*time.Minute), start.Add(20*time.Minute)
	workoutID := confirmWorkoutForReport(t, env, end, []strength.DraftSet{
		{ExerciseID: exerciseID, At: &warmupAt, WeightKg: 150, Reps: 3, Warmup: true},
		{ExerciseID: exerciseID, At: &workAt, WeightKg: 95, Reps: 2},
	})
	planID := openPlanForReport(t, env, exerciseID, start)

	report := readWorkoutReport(t, env, deviceWorkoutReportID)
	if !report.Found || report.StartDay != "2026-12-23" {
		t.Fatalf("report = %+v", report)
	}
	for _, want := range []string{
		`"device_workout_id":"` + deviceWorkoutReportID + `"`,
		`"strength_workout_id":"` + string(workoutID) + `"`,
		`"duration_seconds":3600`, `"average_heart_rate_bpm":128`, `"active_energy_kcal":210`,
		`"heart_rate":[{"minute":0,"bpm":110},{"minute":1,"bpm":128}]`,
		`"weight":150,"reps":3,"warmup":true,"record":false`,
		`"weight":95,"reps":2,"warmup":false,"record":true`,
		`"previous":{"day":"2026-12-23","sets":[{"weight":100,"reps":1`,
		`"best":{"e1rm":100,"weight":100}`, string(planID), "which prescribed parts were completed",
		"untrusted data",
	} {
		if !strings.Contains(report.Prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, report.Prompt)
		}
	}
}

func TestCompatWorkoutReportPrefersExactWorkoutIDEvenWithAnOverlap(t *testing.T) {
	env := newX4Env(t)
	exerciseID := strength.ExerciseID(x4CreateExercise(t, env))
	start, end := fixedNow.Add(-time.Hour), fixedNow
	uploadWorkoutForReport(t, env, "Strength training", start, end)
	at := start.Add(10 * time.Minute)
	confirmWorkoutForReport(t, env, end, []strength.DraftSet{
		{ExerciseID: exerciseID, At: &at, WeightKg: 99, Reps: 5},
	})
	draft, err := env.mem.CreateDraft(t.Context(), strength.Draft{
		Kind: strength.DraftWorkout, WorkoutID: deviceWorkoutReportID,
		Body: strength.DraftBody{Sets: []strength.DraftSet{{ExerciseID: exerciseID, At: &at, WeightKg: 50, Reps: 6}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := env.svc.currentStrength().Settle(t.Context(), strength.SettlementCommand{
		DraftID: draft.ID, ExpectedRevision: draft.Revision, Action: strength.SettleSave,
		LegacyClientMsgID: "report-confirm", At: end,
	})
	if err != nil || result.Outcome != strength.SettlementApplied {
		t.Fatalf("confirm exact workout: %+v, %v", result, err)
	}

	report := readWorkoutReport(t, env, deviceWorkoutReportID)
	if !report.Found || !strings.Contains(report.Prompt, `"weight":50,"reps":6`) ||
		strings.Contains(report.Prompt, `"weight":99`) || strings.Contains(report.Prompt, "Multiple strength workouts overlap") {
		t.Fatalf("exact report = %+v", report)
	}
}

func TestCompatWorkoutReportLinksOnlyConfirmedLooseSets(t *testing.T) {
	env := newX4Env(t)
	exerciseID := strength.ExerciseID(x4CreateExercise(t, env))
	start, end := fixedNow.Add(-90*time.Minute), fixedNow.Add(-30*time.Minute)
	uploadWorkoutForReport(t, env, "Strength training", start, end)
	otherWorkout := confirmWorkoutForReport(t, env, start.Add(-time.Minute), []strength.DraftSet{
		{ExerciseID: exerciseID, WeightKg: 40, Reps: 10},
	})
	at := start.Add(20 * time.Minute)
	if _, err := env.mem.AddSets(t.Context(), []strength.Set{
		{ID: "set-loose", ExerciseID: exerciseID, At: at, WeightKg: 65, Reps: 5},
		{ID: "set-undone", ExerciseID: exerciseID, At: at, WeightKg: 77, Reps: 5},
		{ID: "set-owned-elsewhere", ExerciseID: exerciseID, At: at, WeightKg: 99, Reps: 5, WorkoutID: otherWorkout},
		{ID: "set-at-window-end", ExerciseID: exerciseID, At: end, WeightKg: 88, Reps: 5},
	}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := env.mem.UndoSet(t.Context(), "set-undone", end); err != nil || !changed {
		t.Fatalf("undo set: changed=%v, err=%v", changed, err)
	}
	report := readWorkoutReport(t, env, deviceWorkoutReportID)
	if !report.Found {
		t.Fatal("phone strength report missing")
	}
	for _, want := range []string{`"set_id":"set-loose"`, `"weight":65,"reps":5`, `"record":true`, `"active_energy_kcal":210`} {
		if !strings.Contains(report.Prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, report.Prompt)
		}
	}
	for _, excluded := range []string{`"strength_workout_id"`, `"weight":77`, `"weight":99`, `"weight":88`} {
		if strings.Contains(report.Prompt, excluded) {
			t.Errorf("prompt unexpectedly includes %q:\n%s", excluded, report.Prompt)
		}
	}
}

func TestCompatWorkoutReportLeavesOverlappingStrengthWorkoutsUnmatched(t *testing.T) {
	env := newX4Env(t)
	exerciseID := strength.ExerciseID(x4CreateExercise(t, env))
	start, end := fixedNow.Add(-time.Hour), fixedNow
	uploadWorkoutForReport(t, env, "Strength training", start, end)
	firstAt, secondAt := start.Add(5*time.Minute), start.Add(30*time.Minute)
	first := confirmWorkoutForReport(t, env, end, []strength.DraftSet{
		{ExerciseID: exerciseID, At: &firstAt, WeightKg: 61, Reps: 5},
	})
	second := confirmWorkoutForReport(t, env, end, []strength.DraftSet{
		{ExerciseID: exerciseID, At: &secondAt, WeightKg: 82, Reps: 5},
	})
	planID := openPlanForReport(t, env, exerciseID, start)

	report := readWorkoutReport(t, env, deviceWorkoutReportID)
	if !report.Found || !strings.Contains(report.Prompt, "Multiple strength workouts overlap") ||
		!strings.Contains(report.Prompt, string(planID)) || !strings.Contains(report.Prompt, `"average_heart_rate_bpm":128`) {
		t.Fatalf("ambiguous report = %+v", report)
	}
	for _, excluded := range []string{string(first), string(second), `"weight":61`, `"weight":82`, `action="show"`} {
		if strings.Contains(report.Prompt, excluded) {
			t.Errorf("ambiguous report includes %q:\n%s", excluded, report.Prompt)
		}
	}
}

func TestCompatWorkoutReportUsesPhoneDayForPlanWithoutSets(t *testing.T) {
	env := newX4Env(t)
	exerciseID := strength.ExerciseID(x4CreateExercise(t, env))
	loc := time.FixedZone("owner", -8*60*60)
	st, err := strength.New(strength.Options{Store: env.mem, Clock: env.svc.clock, Location: loc})
	if err != nil {
		t.Fatal(err)
	}
	env.svc.setStrength(st)
	start := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	uploadWorkoutForReport(t, env, " Strength training ", start, start.Add(time.Hour))
	planID := openPlanForReport(t, env, exerciseID, start)
	otherDay := openPlanForReport(t, env, exerciseID, start.AddDate(0, 0, 1))

	report := readWorkoutReport(t, env, deviceWorkoutReportID)
	if !report.Found || report.StartDay != "2026-12-22" {
		t.Fatalf("report = %+v", report)
	}
	for _, want := range []string{`action="show"`, `id="` + string(planID) + `"`, `"sets":4,"reps":8`, `"duration_seconds":3600`} {
		if !strings.Contains(report.Prompt, want) {
			t.Errorf("plan-only prompt missing %q:\n%s", want, report.Prompt)
		}
	}
	if strings.Contains(report.Prompt, string(otherDay)) || strings.Contains(report.Prompt, `"record"`) {
		t.Fatalf("plan-only prompt includes another day's plan or set details:\n%s", report.Prompt)
	}
}

func TestCompatWorkoutReportWithPhoneMeasurementsOnly(t *testing.T) {
	env := newX4Env(t)
	uploadWorkoutForReport(t, env, "Strength training", fixedNow.Add(-time.Hour), fixedNow)
	report := readWorkoutReport(t, env, deviceWorkoutReportID)
	if !report.Found || report.StartDay != "2026-12-23" ||
		!strings.Contains(report.Prompt, "No confirmed sets were matched to this phone workout") ||
		!strings.Contains(report.Prompt, `"duration_seconds":3600`) || strings.Contains(report.Prompt, `"record"`) {
		t.Fatalf("measurements-only report = %+v", report)
	}
	if missing := readWorkoutReport(t, env, "unknown-workout"); missing != (compatWorkoutReportResponse{}) {
		t.Fatalf("unknown report = %+v", missing)
	}
}

func TestCompatWorkoutReportReadsDeviceToolReceipt(t *testing.T) {
	env := newX4Env(t)
	tasks := devices.WorkoutTaskFunc(func(_ context.Context, task devices.WorkoutTask) (devices.WorkoutTaskConfirmation, error) {
		return devices.WorkoutTaskConfirmation{TaskID: task.ID, Created: true}, nil
	})
	workouts, err := devices.NewWorkouts(env.devStore, tasks, env.svc.clock, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workouts.Submit(t.Context(), devices.WorkoutReport{
		ID: deviceWorkoutReportID, Activity: "Strength training", Start: fixedNow.Add(-time.Hour), End: fixedNow,
	}); err != nil {
		t.Fatal(err)
	}
	report := readWorkoutReport(t, env, deviceWorkoutReportID)
	if !report.Found || !strings.Contains(report.Prompt, `"duration_seconds":3600`) || strings.Contains(report.Prompt, `"active_energy_kcal"`) {
		t.Fatalf("device tool report = %+v", report)
	}
}

func TestCompatWorkoutReportKeepsNonStrengthFallback(t *testing.T) {
	for _, activity := range []string{"Running", "Swimming", "Elliptical", "Workout (HealthKit activity 3000)"} {
		t.Run(activity, func(t *testing.T) {
			env := newX4Env(t)
			exerciseID := strength.ExerciseID(x4CreateExercise(t, env))
			start, end := fixedNow.Add(-time.Hour), fixedNow
			uploadWorkoutForReport(t, env, activity, start, end)
			at := start.Add(10 * time.Minute)
			confirmWorkoutForReport(t, env, end, []strength.DraftSet{
				{ExerciseID: exerciseID, At: &at, WeightKg: 65, Reps: 8},
			})
			openPlanForReport(t, env, exerciseID, start)
			if report := readWorkoutReport(t, env, deviceWorkoutReportID); report != (compatWorkoutReportResponse{}) {
				t.Fatalf("non-strength report = %+v", report)
			}
		})
	}
}

func uploadWorkoutForReport(t *testing.T, env *x4Env, activity string, start, end time.Time) {
	t.Helper()
	energy, heartRate := 210.0, 128.0
	body, err := json.Marshal(compatWorkoutReport{
		ID: strings.ToUpper(deviceWorkoutReportID), Activity: activity,
		Title: "Strength training", Source: "Watch", Start: start, End: end,
		EnabledAt: start.Add(-time.Minute), Duration: end.Sub(start).Seconds(),
		Energy: &energy, HeartRateAvg: &heartRate,
		HeartRate: []compatWorkoutHR{{Minute: 0, BPM: 110}, {Minute: 1, BPM: 128}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := compatTestRequest(t, env.svc.compatHTTP(), http.MethodPost, compatWorkoutsPath, string(body),
		map[string]string{"X-Health-Workout-Task": devices.TaskID(deviceWorkoutReportID)})
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
}

func confirmWorkoutForReport(t *testing.T, env *x4Env, at time.Time, sets []strength.DraftSet) strength.WorkoutID {
	t.Helper()
	st, ctx := env.svc.currentStrength(), t.Context()
	draft, err := st.CreateDraft(ctx, strength.DraftWorkout, nil)
	if err != nil {
		t.Fatal(err)
	}
	draft, err = st.SaveDraft(ctx, draft.ID, draft.Revision, strength.DraftBody{Sets: sets})
	if err != nil {
		t.Fatal(err)
	}
	result, err := st.Settle(ctx, strength.SettlementCommand{
		DraftID: draft.ID, ExpectedRevision: draft.Revision, Action: strength.SettleSave,
		LegacyClientMsgID: "report-confirm", At: at,
	})
	if err != nil || result.Outcome != strength.SettlementApplied || result.Receipt == nil || result.Receipt.WorkoutID == "" {
		t.Fatalf("confirm workout: %+v, %v", result, err)
	}
	return result.Receipt.WorkoutID
}

func openPlanForReport(t *testing.T, env *x4Env, exerciseID strength.ExerciseID, day time.Time) strength.DraftID {
	t.Helper()
	st, ctx := env.svc.currentStrength(), t.Context()
	draft, err := st.CreateDraft(ctx, strength.DraftPlan, &day)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveDraft(ctx, draft.ID, draft.Revision, strength.DraftBody{
		PlanEntries: []strength.PlanEntry{{ExerciseID: exerciseID, Sets: 4, Reps: 8}},
	}); err != nil {
		t.Fatal(err)
	}
	return draft.ID
}

func readWorkoutReport(t *testing.T, env *x4Env, id string) compatWorkoutReportResponse {
	t.Helper()
	body, err := json.Marshal(compatWorkoutReportRequest{WorkoutID: id, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	code, _, raw := x4Post(t, env.svc, compatWorkoutReportPath, string(body))
	var report compatWorkoutReportResponse
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &report) != nil {
		t.Fatalf("report: %d %s", code, raw)
	}
	return report
}

// TestRenderStrengthWorkoutReportPlanOnly covers the no-sets branch: the model
// is directed to show the plan card, and the plan JSON is still included.
func TestRenderStrengthWorkoutReportPlanOnly(t *testing.T) {
	report := &strength.WorkoutReportContext{
		WorkoutID: "workout-plan-only",
		PlanDraft: "draft-plan-only",
		Plan: []strength.StrengthReportPlanSet{{
			Exercise: "Bench press", Sets: 4, Reps: 8,
		}},
	}
	prompt := renderStrengthWorkoutReport(report, nil, "2026-12-23", "en")
	for _, want := range []string{
		`action="show"`, `id="draft-plan-only"`, `"exercise":"Bench press","sets":4,"reps":8`,
		"Do not mark the plan complete yourself",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestRenderStrengthWorkoutReportEmpty(t *testing.T) {
	prompt := renderStrengthWorkoutReport(&strength.WorkoutReportContext{}, nil, "2026-12-23", "zh-Hans")
	if !strings.Contains(prompt, "Simplified Chinese") || !strings.Contains(prompt, "sentence or a photo") {
		t.Fatalf("empty prompt = %q", prompt)
	}
}
