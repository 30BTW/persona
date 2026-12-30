package strength

import (
	"context"
	"math"
	"testing"
	"time"
)

func seedReportWorkout(t *testing.T, env *testEnv) WorkoutID {
	t.Helper()
	ctx := context.Background()
	workoutID := WorkoutID("workout-report-1")
	env.store.workouts[workoutID] = Workout{
		ID: workoutID, Start: testNow, End: testNow, CreatedAt: testNow,
	}
	add := func(id string, ex ExerciseID, at time.Time, weight float64, reps int, warmup bool, workout WorkoutID) {
		t.Helper()
		_, err := env.store.AddSets(ctx, []Set{{
			ID: SetID(id), ExerciseID: ex, WeightKg: weight, Reps: reps,
			Warmup: warmup, At: at, WorkoutID: workout,
		}})
		if err != nil {
			t.Fatalf("add set %s: %v", id, err)
		}
	}
	// Older session: two days ago, and the previous day's session. Best over
	// all history is 50x8 (e1rm ~63.3); the previous session is the 12-22 one.
	add("set-history-old", "ex-bench", testNow.AddDate(0, 0, -2), 45, 10, false, "workout-old")
	add("set-history-prev", "ex-bench", testNow.AddDate(0, 0, -1), 50, 8, false, "workout-prev")
	// A pre-start set linked to this workout must stay in the current session,
	// never in the previous-session comparison.
	add("set-early-linked", "ex-bench", testNow.Add(-time.Hour), 55, 8, false, workoutID)
	add("set-warmup", "ex-bench", testNow, 20, 10, true, workoutID)
	add("set-60x8", "ex-bench", testNow, 60, 8, false, workoutID)
	add("set-65x5", "ex-bench", testNow, 65, 5, false, workoutID)
	add("set-40x12", "ex-bench", testNow, 40, 12, false, workoutID)
	// Squat has no prior session, so none of its sets is a record.
	add("set-squat-100x5", "ex-squat", testNow, 100, 5, false, workoutID)
	return workoutID
}

func seedReportPlan(t *testing.T, env *testEnv, id DraftID, day time.Time, entries ...PlanEntry) DraftID {
	t.Helper()
	created, err := env.store.CreateDraft(context.Background(), Draft{
		ID: id, Kind: DraftPlan, Status: DraftOpen, Revision: 1, PlanDay: &day,
		Card:      CardReference{ID: CardID("card-" + string(id)), ConversationID: "conv-plan", Version: 1},
		CreatedAt: testNow, UpdatedAt: testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.SaveDraft(context.Background(), created.ID, 1, DraftBody{PlanEntries: entries}, testNow); err != nil {
		t.Fatal(err)
	}
	return created.ID
}

func TestWorkoutReportContextSetsHistoryRecordsAndPlan(t *testing.T) {
	env := newTestEnv(t)
	workoutID := seedReportWorkout(t, env)
	planDay := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	planID := seedReportPlan(t, env, "draft-plan-today", planDay,
		PlanEntry{ExerciseID: "ex-bench", Sets: 4, Reps: 8},
		PlanEntry{ExerciseID: "ex-squat", Sets: 5, Reps: 5},
	)
	seedReportPlan(t, env, "draft-plan-other-day", planDay.AddDate(0, 0, 1),
		PlanEntry{ExerciseID: "ex-bench", Sets: 3, Reps: 10})

	report, err := env.strength.WorkoutReportContext(context.Background(), workoutID)
	if err != nil {
		t.Fatal(err)
	}
	if report == nil {
		t.Fatal("report is nil")
	}
	if report.Start != testNow || report.WorkoutID != workoutID {
		t.Fatalf("header = %+v", report)
	}
	if len(report.Exercises) != 2 {
		t.Fatalf("exercises = %+v", report.Exercises)
	}

	bench := report.Exercises[0]
	if bench.Exercise != "Bench press" {
		t.Fatalf("first exercise = %q", bench.Exercise)
	}
	if len(bench.Sets) != 5 {
		t.Fatalf("bench sets = %+v", bench.Sets)
	}
	// Current session, oldest first, including the linked pre-start set and
	// the warm-up row.
	got := []struct {
		weight float64
		reps   int
		warmup bool
		record bool
	}{
		{bench.Sets[0].Weight, bench.Sets[0].Reps, bench.Sets[0].Warmup, bench.Sets[0].Record},
		{bench.Sets[1].Weight, bench.Sets[1].Reps, bench.Sets[1].Warmup, bench.Sets[1].Record},
		{bench.Sets[2].Weight, bench.Sets[2].Reps, bench.Sets[2].Warmup, bench.Sets[2].Record},
		{bench.Sets[3].Weight, bench.Sets[3].Reps, bench.Sets[3].Warmup, bench.Sets[3].Record},
		{bench.Sets[4].Weight, bench.Sets[4].Reps, bench.Sets[4].Warmup, bench.Sets[4].Record},
	}
	want := []struct {
		weight float64
		reps   int
		warmup bool
		record bool
	}{
		{55, 8, false, true},  // beats prior best weight 50
		{20, 10, true, false}, // warm-up never a record
		{60, 8, false, true},  // e1rm 76 > 63.3
		{65, 5, false, true},  // beats running best
		{40, 12, false, false},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("set %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	if bench.Previous == nil {
		t.Fatal("previous session missing")
	}
	if bench.Previous.Day != "2026-12-22" || len(bench.Previous.Sets) != 1 {
		t.Fatalf("previous = %+v", bench.Previous)
	}
	if bench.Previous.Sets[0] != (StrengthReportSet{Weight: 50, Reps: 8}) {
		t.Fatalf("previous set = %+v", bench.Previous.Sets[0])
	}
	if bench.Best["weight"] != 50 {
		t.Fatalf("best weight = %v", bench.Best["weight"])
	}
	if math.Abs(bench.Best["e1rm"]-estimateOneRM(50, 8)) > 1e-9 {
		t.Fatalf("best e1rm = %v", bench.Best["e1rm"])
	}

	squat := report.Exercises[1]
	if squat.Exercise != "Back squat" || squat.Previous != nil {
		t.Fatalf("squat = %+v", squat)
	}
	if len(squat.Sets) != 1 || squat.Sets[0].Record {
		t.Fatalf("squat sets = %+v", squat.Sets)
	}

	if report.PlanDraft != planID {
		t.Fatalf("plan draft = %q, want %q", report.PlanDraft, planID)
	}
	if len(report.Plan) != 2 || report.Plan[0] != (StrengthReportPlanSet{Exercise: "Bench press", Sets: 4, Reps: 8}) ||
		report.Plan[1] != (StrengthReportPlanSet{Exercise: "Back squat", Sets: 5, Reps: 5}) {
		t.Fatalf("plan = %+v", report.Plan)
	}
}

func TestWorkoutReportContextMissingWorkout(t *testing.T) {
	env := newTestEnv(t)
	report, err := env.strength.WorkoutReportContext(context.Background(), "workout-missing")
	if err != nil {
		t.Fatal(err)
	}
	if report != nil {
		t.Fatalf("report = %+v, want nil", report)
	}
}

func TestWorkoutReportContextIncludesDeletedExerciseName(t *testing.T) {
	env := newTestEnv(t)
	workoutID := seedReportWorkout(t, env)
	deletedAt := testNow
	env.store.exercises["ex-gone"] = Exercise{
		ID: "ex-gone", Name: "Retired lift", CreatedAt: testNow, UpdatedAt: testNow, DeletedAt: &deletedAt,
	}
	env.store.sets = append(env.store.sets, Set{
		ID: SetID("set-gone"), ExerciseID: "ex-gone", WeightKg: 30, Reps: 6,
		At: testNow, WorkoutID: workoutID, Seq: 999,
	})
	report, err := env.strength.WorkoutReportContext(context.Background(), workoutID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ex := range report.Exercises {
		if ex.Exercise == "Retired lift" {
			found = true
		}
	}
	if !found {
		t.Fatalf("deleted exercise name missing: %+v", report.Exercises)
	}
}

func TestDeviceWorkoutReportContextKeepsSetsOnTheOwnerStartDay(t *testing.T) {
	env := newTestEnv(t)
	env.strength.location = time.FixedZone("owner", -8*60*60)
	start := time.Date(2026, 12, 23, 7, 45, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	_, err := env.store.AddSets(t.Context(), []Set{
		{ID: "before-workout", ExerciseID: "ex-bench", At: start.Add(-time.Minute), WeightKg: 35, Reps: 5},
		{ID: "in-workout", ExerciseID: "ex-bench", At: start, WeightKg: 45, Reps: 5},
		{ID: "next-day", ExerciseID: "ex-bench", At: start.Add(20 * time.Minute), WeightKg: 55, Reps: 5},
	})
	if err != nil {
		t.Fatal(err)
	}
	planID := seedReportPlan(t, env, "draft-owner-day", start, PlanEntry{ExerciseID: "ex-bench", Sets: 1, Reps: 5})

	report, err := env.strength.DeviceWorkoutReportContext(t.Context(), start, end)
	if err != nil || report == nil || report.WorkoutID != "" || report.Ambiguous || report.PlanDraft != planID || !report.Start.Equal(start) {
		t.Fatalf("report = %+v, err = %v", report, err)
	}
	if len(report.Exercises) != 1 || len(report.Exercises[0].Sets) != 1 {
		t.Fatalf("exercises = %+v", report.Exercises)
	}
	bench := report.Exercises[0]
	if bench.Sets[0] != (StrengthReportSet{SetID: "in-workout", Weight: 45, Reps: 5, Record: true}) ||
		bench.Previous == nil || bench.Previous.Day != "2026-12-22" || len(bench.Previous.Sets) != 1 || bench.Previous.Sets[0].Weight != 35 {
		t.Fatalf("bench = %+v, previous = %+v", bench, bench.Previous)
	}
}

func TestDeviceWorkoutReportContextSkipsOverlappingWorkoutFromAnotherDay(t *testing.T) {
	env := newTestEnv(t)
	start := time.Date(2026, 12, 23, 0, 10, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	id := WorkoutID("workout-previous-day")
	env.store.workouts[id] = Workout{ID: id, Start: start.Add(-30 * time.Minute), End: start.Add(30 * time.Minute)}
	if _, err := env.store.AddSets(t.Context(), []Set{{
		ID: "set-other-day", ExerciseID: "ex-bench", At: start.Add(time.Minute), WorkoutID: id, WeightKg: 55, Reps: 5,
	}}); err != nil {
		t.Fatal(err)
	}
	report, err := env.strength.DeviceWorkoutReportContext(t.Context(), start, end)
	if err != nil || report == nil || report.WorkoutID != "" || len(report.Exercises) != 0 {
		t.Fatalf("report = %+v, err = %v", report, err)
	}
}

func TestWorkoutReportContextUsesLatestSessionAndSharedOneRepMax(t *testing.T) {
	env := newTestEnv(t)
	workoutID := WorkoutID("current-workout")
	env.store.workouts[workoutID] = Workout{ID: workoutID, Start: testNow, End: testNow}
	sets, err := env.store.AddSets(t.Context(), []Set{
		{ID: "older-single", ExerciseID: "ex-bench", At: testNow.Add(-4 * time.Hour), WorkoutID: "older-workout", WeightKg: 100, Reps: 1},
		{ID: "last-warmup", ExerciseID: "ex-bench", At: testNow.Add(-2 * time.Hour), WorkoutID: "previous-workout", WeightKg: 140, Reps: 6, Warmup: true},
		{ID: "last-working", ExerciseID: "ex-bench", At: testNow.Add(-time.Hour), WorkoutID: "previous-workout", WeightKg: 90, Reps: 3},
		{ID: "current-warmup", ExerciseID: "ex-bench", At: testNow, WorkoutID: workoutID, WeightKg: 150, Reps: 5, Warmup: true},
		{ID: "current-record", ExerciseID: "ex-bench", At: testNow, WorkoutID: workoutID, WeightKg: 95, Reps: 2},
	})
	if err != nil {
		t.Fatal(err)
	}

	report, err := env.strength.WorkoutReportContext(t.Context(), workoutID)
	if err != nil || report == nil || len(report.Exercises) != 1 {
		t.Fatalf("report = %+v, err = %v", report, err)
	}
	bench := report.Exercises[0]
	if bench.Previous == nil || len(bench.Previous.Sets) != 2 || bench.Previous.Sets[0].Weight != 140 || bench.Previous.Sets[1].Weight != 90 {
		t.Fatalf("previous session = %+v", bench.Previous)
	}
	if bench.Best["e1rm"] != 100 || bench.Best["weight"] != 100 || len(bench.Sets) != 2 || bench.Sets[0].Record || !bench.Sets[1].Record {
		t.Fatalf("bench = %+v", bench)
	}
	grouped := BuildReport("", testNow.Add(-24*time.Hour), testNow, nil, sets[:3], nil)
	if len(grouped.Exercises) != 1 || grouped.Exercises[0].EstimatedOneRMKg != 100 {
		t.Fatalf("historical report = %+v", grouped)
	}
}
