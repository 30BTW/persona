package strength

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestWorkoutSearchResumesAcrossSparseEqualTimePages(t *testing.T) {
	e := newTestEnv(t)
	for i := range 51 {
		id := WorkoutID(fmt.Sprintf("session-%02d", i))
		e.store.workouts[id] = Workout{ID: id, Start: testNow, End: testNow}
	}
	_, err := e.store.AddSets(t.Context(), []Set{{ID: "only-match", ExerciseID: "ex-bench", WorkoutID: "session-50", At: testNow, Reps: 5}})
	if err != nil {
		t.Fatal(err)
	}
	f := WorkoutFilter{ExerciseID: "ex-bench"}
	page, err := e.strength.ReadWorkouts(t.Context(), f, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Workouts) != 0 || page.NextCursor == "" {
		t.Fatal(page)
	}
	last, err := e.strength.ReadWorkouts(t.Context(), f, 1, page.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Workouts) != 1 || last.Workouts[0].ID != "session-50" || last.NextCursor != "" {
		t.Fatal(last)
	}
	if _, err := e.strength.ReadWorkouts(t.Context(), WorkoutFilter{}, 1, page.NextCursor); !errors.Is(err, ErrInvalidState) {
		t.Fatal("accepted a different search")
	}
	e.store.workouts["new"] = Workout{ID: "new", Start: testNow.Add(time.Minute)}
	if _, err := e.strength.ReadWorkouts(t.Context(), f, 1, page.NextCursor); !errors.Is(err, ErrInvalidState) {
		t.Fatal("accepted shifted page")
	}
}

func TestBoundedHistoryResumesWithoutPartialResults(t *testing.T) {
	s, writer, hub := newDirectSetStrength(t)
	store := s.store.(*RecordStore)
	ex := recordTestExercise(t, store, "Bench")
	inputs := []LogSetInput{}
	for i := range 7 {
		inputs = append(inputs, LogSetInput{ID: SetID(fmt.Sprintf("set-%d", i)), ExerciseID: ex.ID, Reps: 3, WeightKg: 15})
	}
	if _, err := writer.LogSets(t.Context(), inputs); err != nil {
		t.Fatal(err)
	}
	filter := SetFilter{ActiveOnly: true, ExerciseID: ex.ID, Limit: 2}
	for _, high := range []int64{3, 6} {
		ctx := context.WithValue(t.Context(), historyBudgetKey{}, &historyBudget{remaining: 3})
		rows, err := store.ListSets(ctx, filter)
		if !errors.Is(err, ErrHistoryPending) || len(rows) != 0 || store.sets.High != high {
			t.Fatalf("high=%d rows=%v err=%v", store.sets.High, rows, err)
		}
	}
	rows, err := store.ListSets(BoundedHistory(t.Context()), filter)
	if err != nil || len(rows) != 2 || rows[0].ID != "set-5" || rows[1].ID != "set-6" {
		t.Fatalf("%v %v", rows, err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if got := hub.scans[len(hub.scans)-1]; got.AfterSeq != "6" || got.Collection != colSets {
		t.Fatal(got)
	}
}

func TestPhoneMatchIndexUsesHalfOpenIntervalsAndTies(t *testing.T) {
	s, _, hub := newDirectSetStrength(t)
	start, end := recordNow, recordNow.Add(time.Hour)
	for _, w := range []workoutDTO{
		{ID: "before", Start: start.Add(-time.Hour), End: start},
		{ID: "point", Start: start, End: start},
		{ID: "at-end", Start: end, End: end.Add(time.Hour)},
	} {
		seedRecord(t, hub, colWorkouts, workoutRecordKey(w.ID), w)
	}
	matched, ambiguous, err := s.phoneMatch(BoundedHistory(t.Context()), start, end)
	if err != nil || ambiguous || matched == nil || matched.ID != "point" {
		t.Fatalf("%v %v %v", matched, ambiguous, err)
	}
	matched, ambiguous, err = s.phoneMatch(BoundedHistory(t.Context()), start.Add(-time.Minute), end)
	if err != nil || !ambiguous || matched != nil {
		t.Fatalf("%v %v %v", matched, ambiguous, err)
	}
}
