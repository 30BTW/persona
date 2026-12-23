package strength

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"
)

func newDirectSetStrength(t *testing.T) (*Strength, *Strength, *strengthRecordHub) {
	t.Helper()
	store, hub, sdkHub := newStrengthRecordStore(t)
	strength, err := New(Options{Store: store, Clock: newTestClock(recordNow), Location: time.UTC, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := New(Options{Store: NewRecordStore(sdkHub), Clock: newTestClock(recordNow), Location: time.UTC, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	return strength, restarted, hub
}

func TestLogSetsReplayAndUndoAcrossRestart(t *testing.T) {
	strength, restarted, hub := newDirectSetStrength(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, strength.store.(*RecordStore), "Direct Bench")
	at := recordNow.Add(-time.Hour)
	inputs := []LogSetInput{
		{ID: "set-direct-1", ExerciseID: exercise.ID, WeightKg: 60.25, Reps: 5, Warmup: true, At: &at},
		{ID: "set-direct-2", ExerciseID: exercise.ID, WeightKg: 61, Reps: 6},
	}
	first, err := strength.LogSets(ctx, inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].ID != "set-direct-1" || !first[0].At.Equal(at) ||
		first[0].WeightKg != 60.25 || !first[0].Warmup || first[1].At.IsZero() {
		t.Fatalf("unexpected logged sets: %+v", first)
	}

	// A retry after constructing a new store must return the committed rows,
	// not insert or replace them with the retry's changed measurements.
	retryInputs := []LogSetInput{
		{ID: inputs[0].ID, ExerciseID: exercise.ID, WeightKg: 99, Reps: 100},
		{ID: inputs[1].ID, ExerciseID: exercise.ID, WeightKg: 99, Reps: 100},
	}
	replayed, err := restarted.LogSets(ctx, retryInputs)
	if err != nil {
		t.Fatal(err)
	}
	if replayed[0].WeightKg != 60.25 || replayed[0].Reps != 5 || replayed[0].Seq != first[0].Seq ||
		replayed[1].WeightKg != 61 || replayed[1].Reps != 6 || replayed[1].Seq != first[1].Seq {
		t.Fatalf("retry did not return originals: %+v", replayed)
	}

	undone, changed, err := restarted.UndoSet(ctx, inputs[0].ID)
	if err != nil || !changed || undone == nil || undone.DeletedAt == nil {
		t.Fatalf("first undo = %+v changed=%v err=%v", undone, changed, err)
	}
	undoSeq := undone.Seq
	hub.mu.Lock()
	highBefore := hub.seq[colSets]
	hub.mu.Unlock()
	again, changed, err := restarted.UndoSet(ctx, inputs[0].ID)
	if err != nil || changed || again == nil || again.Seq != undoSeq || again.DeletedAt == nil {
		t.Fatalf("repeated undo = %+v changed=%v err=%v", again, changed, err)
	}
	hub.mu.Lock()
	highAfter := hub.seq[colSets]
	hub.mu.Unlock()
	if highAfter != highBefore {
		t.Fatalf("repeated undo advanced sequence %d -> %d", highBefore, highAfter)
	}
	missing, changed, err := restarted.UndoSet(ctx, "set-does-not-exist")
	if err != nil || changed || missing != nil {
		t.Fatalf("missing undo = %+v changed=%v err=%v", missing, changed, err)
	}

	withTombstone, err := restarted.LogSets(ctx, retryInputs[:1])
	if err != nil {
		t.Fatal(err)
	}
	if len(withTombstone) != 1 || withTombstone[0].DeletedAt == nil ||
		withTombstone[0].Seq != undoSeq || withTombstone[0].WeightKg != 60.25 {
		t.Fatalf("idempotent retry after undo = %+v", withTombstone)
	}
	hub.mu.Lock()
	count := len(hub.records[colSets])
	hub.mu.Unlock()
	if count != 2 {
		t.Fatalf("stored sets = %d, want 2", count)
	}
}

func TestLogSetsReplayAfterExerciseDeletion(t *testing.T) {
	strength, restarted, hub := newDirectSetStrength(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, strength.store.(*RecordStore), "Deleted Exercise Replay")
	input := LogSetInput{ID: "set-replay-deleted-exercise", ExerciseID: exercise.ID, WeightKg: 70, Reps: 8}
	first, err := strength.LogSets(ctx, []LogSetInput{input})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strength.DeleteExercise(ctx, exercise.ID); err != nil {
		t.Fatal(err)
	}

	retry := input
	retry.WeightKg = 99
	retry.Reps = 100
	replayed, err := restarted.LogSets(ctx, []LogSetInput{retry})
	if err != nil {
		t.Fatalf("replay committed set after exercise deletion: %v", err)
	}
	if len(replayed) != 1 || replayed[0].ID != first[0].ID ||
		replayed[0].WeightKg != first[0].WeightKg || replayed[0].Reps != first[0].Reps ||
		replayed[0].DeletedAt == nil {
		t.Fatalf("replay did not return the deleted exercise's original row: %+v", replayed)
	}
	again, err := restarted.LogSets(ctx, []LogSetInput{retry})
	if err != nil || len(again) != 1 || again[0].Seq != replayed[0].Seq {
		t.Fatalf("second replay changed the committed row: %+v err=%v", again, err)
	}

	newSet := retry
	newSet.ID = "set-new-after-exercise-deletion"
	if _, err := restarted.LogSets(ctx, []LogSetInput{newSet}); !errors.Is(err, ErrInvalidSet) {
		t.Fatalf("new set for deleted exercise error = %v, want ErrInvalidSet", err)
	}
	hub.mu.Lock()
	count := len(hub.records[colSets])
	hub.mu.Unlock()
	if count != 1 {
		t.Fatalf("stored sets = %d, want 1", count)
	}
}

func TestLogSetsValidationAndDeletedExercise(t *testing.T) {
	strength, _, _ := newDirectSetStrength(t)
	ctx := context.Background()
	store := strength.store.(*RecordStore)
	exercise := recordTestExercise(t, store, "Validated Bench")
	validAt := recordNow.Add(-time.Hour)
	base := func() LogSetInput {
		return LogSetInput{ID: "set-valid", ExerciseID: exercise.ID, WeightKg: 42.25, Reps: 5, At: &validAt}
	}
	tests := map[string]func(*LogSetInput){
		"missing id":       func(v *LogSetInput) { v.ID = "" },
		"missing exercise": func(v *LogSetInput) { v.ExerciseID = "" },
		"negative weight":  func(v *LogSetInput) { v.WeightKg = -0.01 },
		"heavy weight":     func(v *LogSetInput) { v.WeightKg = 1000.01 },
		"imprecise weight": func(v *LogSetInput) { v.WeightKg = 42.001 },
		"nan weight":       func(v *LogSetInput) { v.WeightKg = math.NaN() },
		"infinite weight":  func(v *LogSetInput) { v.WeightKg = math.Inf(1) },
		"zero reps":        func(v *LogSetInput) { v.Reps = 0 },
		"many reps":        func(v *LogSetInput) { v.Reps = 1001 },
		"zero time":        func(v *LogSetInput) { v.At = new(time.Time) },
		"before 1900": func(v *LogSetInput) {
			at := time.Date(1899, 12, 31, 23, 59, 59, 0, time.UTC)
			v.At = &at
		},
		"too far future": func(v *LogSetInput) {
			at := recordNow.Add(24*time.Hour + time.Nanosecond)
			v.At = &at
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			input := base()
			mutate(&input)
			if _, err := strength.LogSets(ctx, []LogSetInput{input}); !errors.Is(err, ErrInvalidSet) {
				t.Fatalf("error = %v, want ErrInvalidSet", err)
			}
		})
	}
	batch := make([]LogSetInput, maxLoggedSets+1)
	for i := range batch {
		batch[i] = base()
	}
	if _, err := strength.LogSets(ctx, batch); !errors.Is(err, ErrInvalidSet) {
		t.Fatalf("41-set batch error = %v", err)
	}

	if _, err := strength.DeleteExercise(ctx, exercise.ID); err != nil {
		t.Fatal(err)
	}
	input := base()
	input.ID = "set-after-delete"
	if _, err := strength.LogSets(ctx, []LogSetInput{input}); !errors.Is(err, ErrInvalidSet) {
		t.Fatalf("deleted exercise error = %v", err)
	}
}

func TestLogSetsLinksLatestEligibleWorkout(t *testing.T) {
	strength, _, hub := newDirectSetStrength(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, strength.store.(*RecordStore), "Workout Link Bench")
	at := recordNow.Add(-2 * time.Hour)
	older := WorkoutID("workout-older")
	newer := WorkoutID("workout-newer")
	for _, workout := range []workoutDTO{
		{ID: older, Start: at.Add(-2 * time.Hour), End: at.Add(-90 * time.Minute)},
		{ID: newer, Start: at.Add(-time.Hour), End: at.Add(-30 * time.Minute)},
	} {
		seedRecord(t, hub, colWorkouts, workoutRecordKey(workout.ID), workout)
	}
	inputs := []LogSetInput{
		{ID: "set-linked", ExerciseID: exercise.ID, WeightKg: 50, Reps: 5, At: &at},
		{ID: "set-explicit-workout", ExerciseID: exercise.ID, WeightKg: 50, Reps: 5, At: &at, WorkoutID: "workout-explicit"},
	}
	sets, err := strength.LogSets(ctx, inputs)
	if err != nil {
		t.Fatal(err)
	}
	if sets[0].WorkoutID != newer {
		t.Fatalf("linked workout = %q, want latest eligible %q", sets[0].WorkoutID, newer)
	}
	if sets[1].WorkoutID != "workout-explicit" {
		t.Fatalf("explicit workout = %q", sets[1].WorkoutID)
	}
}

func TestEligibleWorkoutWindowIsInclusive(t *testing.T) {
	start := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	workouts := []Workout{{ID: "workout-window", Start: start, End: start.Add(time.Hour)}}
	tests := []struct {
		name string
		at   time.Time
		want WorkoutID
	}{
		{name: "lower boundary", at: start.Add(-30 * time.Minute), want: "workout-window"},
		{name: "before lower boundary", at: start.Add(-30*time.Minute - time.Nanosecond)},
		{name: "upper boundary", at: start.Add(4 * time.Hour), want: "workout-window"},
		{name: "after upper boundary", at: start.Add(4*time.Hour + time.Nanosecond)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := eligibleWorkoutID(workouts, tc.at); got != tc.want {
				t.Fatalf("eligibleWorkoutID = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLogSetsConcurrentSameIDReconciles(t *testing.T) {
	strength, _, hub := newDirectSetStrength(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, strength.store.(*RecordStore), "Concurrent Bench")
	const callers = 4
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := strength.LogSets(ctx, []LogSetInput{{
				ID: "set-race", ExerciseID: exercise.ID, WeightKg: 55, Reps: 5,
			}})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	hub.mu.Lock()
	count := len(hub.records[colSets])
	hub.mu.Unlock()
	if count != 1 {
		t.Fatalf("stored rows = %d, want 1", count)
	}
}

func TestDeleteExerciseTombstonesAllActiveSets(t *testing.T) {
	strength, _, _ := newDirectSetStrength(t)
	ctx := context.Background()
	store := strength.store.(*RecordStore)
	exercise := recordTestExercise(t, store, "History Bench")
	const setCount = 137 // Crosses the SDK's 128-operation frame and scan pages.
	for first := 0; first < setCount; first += maxLoggedSets {
		end := min(first+maxLoggedSets, setCount)
		batch := make([]LogSetInput, 0, end-first)
		for i := first; i < end; i++ {
			batch = append(batch, LogSetInput{
				ID:         SetID(fmt.Sprintf("set-delete-%03d", i)),
				ExerciseID: exercise.ID, WeightKg: 40, Reps: 5,
			})
		}
		if _, err := strength.LogSets(ctx, batch); err != nil {
			t.Fatalf("log batch %d: %v", first, err)
		}
	}
	if _, err := strength.DeleteExercise(ctx, exercise.ID); err != nil {
		t.Fatal(err)
	}
	sets, err := store.ListSets(ctx, SetFilter{ExerciseID: exercise.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(sets) != setCount {
		t.Fatalf("sets retained = %d, want %d", len(sets), setCount)
	}
	seqs := make(map[SetID]int64, len(sets))
	for _, set := range sets {
		if set.DeletedAt == nil {
			t.Fatalf("set %s was not tombstoned", set.ID)
		}
		seqs[set.ID] = set.Seq
	}
	exercises, err := strength.Exercises(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	var preserved *Exercise
	for i := range exercises {
		if exercises[i].ID == exercise.ID {
			preserved = &exercises[i]
		}
	}
	if preserved == nil || preserved.Name != "History Bench" || preserved.DeletedAt == nil {
		t.Fatalf("deleted exercise history not preserved: %+v", preserved)
	}

	if _, err := strength.DeleteExercise(ctx, exercise.ID); err != nil {
		t.Fatal(err)
	}
	after, err := store.ListSets(ctx, SetFilter{ExerciseID: exercise.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range after {
		if set.Seq != seqs[set.ID] {
			t.Fatalf("repeated deletion advanced %s seq %d -> %d", set.ID, seqs[set.ID], set.Seq)
		}
	}
}
