package strength

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

func TestSingleRepAndTrainingCounts(t *testing.T) {
	e := newTestEnv(t)
	ctx := t.Context()
	id := seedWorkout(t, e)
	e.store.sets = append(e.store.sets,
		Set{ID: "single", ExerciseID: "ex-bench", At: testNow.Add(-time.Second), WeightKg: 100, Reps: 1},
		Set{ID: "warm", ExerciseID: "ex-bench", At: testNow.Add(-time.Second), WeightKg: 180, Reps: 3, Warmup: true, WorkoutID: id},
		Set{ID: "undo", ExerciseID: "ex-bench", At: testNow.Add(-time.Second), WeightKg: 200, Reps: 2, DeletedAt: &testNow})
	found, err := e.strength.toolFind(ctx, "bench")
	if err != nil {
		t.Fatal(err)
	}
	if best := found.Data.([]toolFindItem)[0].Best; best.Weight != 100 || best.E1RM != 100 {
		t.Errorf("find best = %+v", best)
	}
	report, err := e.strength.Report(ctx, ReportQuery{Days: 30})
	if err != nil || report.Sets != 2 || report.Warmups != 1 || report.Standalone != 1 || report.Workouts != 1 || len(report.Exercises) != 1 || report.Exercises[0].EstimatedOneRMKg != 100 {
		t.Errorf("report = %+v err=%v", report, err)
	}
	status, err := e.strength.HealthStatus(ctx, healthapi.StatusRequest{Locale: "en", Now: testNow})
	if err != nil || status.Value != "2 sets" || !strings.Contains(status.Detail, "Warm-ups: 1") || !strings.Contains(status.Detail, "Standalone: 1") {
		t.Errorf("home = %+v err=%v", status, err)
	}
}

func TestEstimatedOneRM(t *testing.T) {
	for _, tc := range []struct {
		weight float64
		reps   int
		want   float64
	}{
		{100, 1, 100}, {90, 10, 120}, {0, 5, 0}, {-1, 1, 0}, {100, 0, 0}, {100, -1, 0},
	} {
		if got := EstimatedOneRM(tc.weight, tc.reps); got != tc.want {
			t.Fatalf("%v x %v = %v, want %v", tc.weight, tc.reps, got, tc.want)
		}
	}
}

func historyItem(t *testing.T, v *wire.View, key string) wire.Component {
	t.Helper()
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Key == key {
				return item
			}
		}
	}
	t.Fatalf("missing %s", key)
	return wire.Component{}
}

func TestTrainingHistoryLocalDaysAndPaging(t *testing.T) {
	ctx := t.Context()
	e := newTestEnv(t)
	e.strength.location = time.FixedZone("east", 8*3600)
	state := `{"page":"strength.exercise","exercise":"ex-bench"}`
	boundary := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	for i := 0; i < 11; i++ {
		e.store.sets = append(e.store.sets, Set{ID: SetID(fmt.Sprint(i)), ExerciseID: "ex-bench", WeightKg: float64(i), Reps: 1, At: boundary.Add(time.Duration(i-11) * time.Minute)})
	}
	e.store.sets = append(e.store.sets,
		Set{ID: "older", ExerciseID: "ex-bench", WeightKg: 110, Reps: 1, WorkoutID: "earlier", At: boundary},
		Set{ID: "max", ExerciseID: "ex-bench", WeightKg: 100, Reps: 1, WorkoutID: "last", At: boundary.Add(time.Minute)},
		Set{ID: "reps", ExerciseID: "ex-bench", WeightKg: 90, Reps: 10, WorkoutID: "last", At: boundary.Add(2 * time.Minute)},
		Set{ID: "warm", ExerciseID: "ex-bench", WeightKg: 200, Reps: 10, Warmup: true, At: boundary.Add(3 * time.Minute)},
		Set{ID: "undo", ExerciseID: "ex-bench", WeightKg: 300, Reps: 10, DeletedAt: &testNow, At: boundary.Add(4 * time.Minute)})
	if _, err := e.store.SetExerciseArchived(ctx, "ex-bench", true, testNow); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		view := renderOK(t, ctx, e.strength, lang, state, writeAccess())
		last := historyItem(t, view, "history-last")
		if last.Title != "2026-12-23" || !strings.Contains(last.Subtitle, "100.0") || !strings.Contains(last.Subtitle, "120.0") {
			t.Fatalf("last: %+v", last)
		}
		if got := historyItem(t, view, "history-working").Text; got != "100.0 kg × 1 · 90.0 kg × 10" {
			t.Fatalf("working sets = %s", got)
		}
		series := historyItem(t, view, "history-trend").Series
		if len(series) != 2 || len(series[0].Points) != 2 || series[0].Points[0].Label != "2026-12-22" || series[0].Points[0].Value != 10 || series[0].Points[1].Value != 110 || series[1].Points[1].Value != 120 {
			t.Fatalf("trend = %+v", series)
		}
		if !slices.Contains(allActionIDs(view), "history.page") {
			t.Fatal("no next page")
		}
		next := actionOK(t, ctx, e.strength, lang, view.State, "history.page", map[string]string{"offset": "10"}, healthapi.NoAccess).View
		if got := historyItem(t, next, "exercise-set-4").Value; got != "0.0 kg × 1" {
			t.Fatalf("oldest = %q", got)
		}
		if !reflect.DeepEqual(historyItem(t, next, "history-trend").Series, series) {
			t.Fatal("paging changed trend")
		}
	}
}

func TestTrainingEmptyAndZeroLoad(t *testing.T) {
	e := newTestEnv(t)
	e.store.sets = []Set{{ID: "warm", ExerciseID: "ex-bench", Warmup: true, WeightKg: 60, Reps: 3, At: testNow}}
	state := `{"page":"strength.exercise","exercise":"ex-bench"}`
	view := renderOK(t, t.Context(), e.strength, "en", state, healthapi.NoAccess)
	historyItem(t, view, "history-empty")
	e.store.sets = append(e.store.sets, Set{ID: "body", ExerciseID: "ex-bench", Reps: 10, At: testNow})
	view = renderOK(t, t.Context(), e.strength, "en", state, healthapi.NoAccess)
	if p := historyItem(t, view, "history-trend").Series[0].Points[0]; p.Value != 0 || p.Missing {
		t.Fatalf("zero: %+v", p)
	}
}

func TestRepeatWorkoutAndPlanStayOpen(t *testing.T) {
	ctx := t.Context()
	e := newTestEnv(t)
	seedPlan(e)
	id := seedWorkout(t, e)
	e.store.sets = append(e.store.sets,
		Set{ID: "prior", ExerciseID: "ex-bench", WeightKg: 55, Reps: 5, At: testNow.Add(-24 * time.Hour)},
		Set{ID: "warm", ExerciseID: "ex-bench", WeightKg: 30, Reps: 4, At: testNow, Warmup: true, WorkoutID: id},
		Set{ID: "undo", ExerciseID: "ex-bench", WeightKg: 100, Reps: 3, At: testNow, DeletedAt: &testNow, WorkoutID: id})
	workout := stateJSON(t, pageState{Page: "strength.workout", Workout: string(id)})
	plans := stateJSON(t, pageState{Page: "strength.plans"})
	for _, state := range []string{workout, plans} {
		if slices.Contains(allActionIDs(renderOK(t, ctx, e.strength, "en", state, healthapi.NoAccess)), "draft.repeat") {
			t.Fatal("repeat exposed without permission")
		}
		req := pageRequest("en", state, healthapi.NoAccess)
		req.Action = "draft.repeat"
		req.Values = map[string]string{"id": "plan-1"}
		if _, err := e.strength.Action(ctx, req); err == nil {
			t.Fatal("unprivileged repeat succeeded")
		}
		view := renderOK(t, ctx, e.strength, "en", state, writeAccess())
		if !slices.Contains(allActionIDs(view), "draft.repeat") {
			t.Fatal("repeat unavailable")
		}
		if state == workout {
			if historyItem(t, view, "workout-working").Value != "1" || historyItem(t, view, "workout-warmups").Value != "1" || historyItem(t, view, "history-working").Text != "55.0 kg × 5" {
				t.Fatal("workout breakdown or comparison wrong")
			}
		}
		draftView := actionOK(t, ctx, e.strength, "en", view.State, "draft.repeat", req.Values, writeAccess()).View
		parsed, err := parsePageState(draftView.State)
		if err != nil || parsed.Page != "strength.draft" || parsed.Revision != 1 {
			t.Fatalf("page = %+v err=%v", parsed, err)
		}
		draft, err := e.store.Draft(ctx, DraftID(parsed.Draft))
		if err != nil || draft.Status != DraftOpen || draft.Kind != DraftWorkout || draft.Card.ID != "" || draft.WorkoutID != "" || e.store.setCount() != 4 {
			t.Fatalf("repeat = %+v err=%v", draft, err)
		}
		rows := draft.Body.Sets
		if state == plans {
			if len(rows) != 3 {
				t.Fatalf("plan = %+v", rows)
			}
			for _, row := range rows {
				if row.WeightKg != 60 || row.Reps != 8 || row.Warmup || row.At != nil {
					t.Fatalf("plan row = %+v", row)
				}
			}
		} else if len(rows) != 2 || rows[0].WeightKg != 60 || rows[0].At != nil || rows[1].At != nil || !rows[1].Warmup {
			t.Fatalf("workout = %+v", rows)
		}
		historyItem(t, draftView, "history-trend")
		var confirm bool
		for _, a := range wire.Actions(draftView) {
			if a.ID == "draft.settle" && a.Confirm != "" {
				confirm = true
			}
		}
		if !confirm {
			t.Fatal("missing confirmation")
		}
	}
	if _, err := e.store.SetExerciseArchived(ctx, "ex-bench", true, testNow); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{workout, plans} {
		req := pageRequest("en", state, writeAccess())
		req.Action = "draft.repeat"
		req.Values = map[string]string{"id": "plan-1"}
		if _, err := e.strength.Action(ctx, req); err == nil {
			t.Fatal("reused archived exercise")
		}
	}
	if drafts, _ := e.store.OpenDrafts(ctx); len(drafts) != 2 {
		t.Fatal("partial drafts persisted")
	}
}

func TestHistoryBeyondNinetyDaysAndWorkoutLimit(t *testing.T) {
	e := newTestEnv(t)
	for i := 0; i <= pageSetLimit; i++ {
		id := WorkoutID(fmt.Sprintf("session-%02d", i))
		e.store.workouts[id] = Workout{ID: id, Start: testNow.AddDate(0, 0, -100)}
	}
	first := renderOK(t, t.Context(), e.strength, "en", `{"page":"strength.workouts"}`, healthapi.NoAccess)
	if !slices.Contains(allActionIDs(first), "history.page") {
		t.Fatal("no earlier workouts")
	}
	next := actionOK(t, t.Context(), e.strength, "en", first.State, "history.page", map[string]string{"offset": "50"}, healthapi.NoAccess).View
	if got := historyItem(t, next, "workout-session-50").Title; got != formatTime(testNow.AddDate(0, 0, -100), time.UTC) {
		t.Fatal(got)
	}
}

func TestHistoryPagesUseSequenceDeltas(t *testing.T) {
	ctx := t.Context()
	s, other, hub := newDirectSetStrength(t)
	store := s.store.(*RecordStore)
	ex := recordTestExercise(t, store, "Bench")
	// Non-monotonic training dates, independent of key and revision order.
	var inputs []LogSetInput
	for i, minutes := range []int{4, 1, 6, 2, 3, 5} {
		at := recordNow.Add(-time.Duration(minutes) * time.Minute)
		inputs = append(inputs, LogSetInput{ID: SetID(fmt.Sprintf("set-%d", i)), ExerciseID: ex.ID, At: &at, WeightKg: float64(minutes), Reps: 1})
	}
	if _, err := s.LogSets(ctx, inputs); err != nil {
		t.Fatal(err)
	}
	f := SetFilter{ExerciseID: ex.ID, From: recordNow.Add(-5 * time.Minute), Until: recordNow.Add(-time.Minute), Limit: 2, ActiveOnly: true}
	rows, err := store.ListSets(ctx, f)
	if err != nil || len(rows) != 2 || rows[0].WeightKg != 3 || rows[1].WeightKg != 2 {
		t.Fatalf("first = %+v err=%v", rows, err)
	}
	f.Offset = 2
	rows, err = store.ListSets(ctx, f)
	if err != nil || len(rows) != 2 || rows[0].WeightKg != 5 || rows[1].WeightKg != 4 {
		t.Fatalf("second = %+v err=%v", rows, err)
	}
	if _, changed, err := other.UndoSet(ctx, "set-3"); err != nil || !changed {
		t.Fatalf("undo = %v err=%v", changed, err)
	}
	f.Offset = 0
	rows, err = store.ListSets(ctx, f)
	if err != nil || len(rows) != 2 || rows[0].WeightKg != 4 || rows[1].WeightKg != 3 {
		t.Fatalf("after undo = %+v err=%v", rows, err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	var after []string
	for _, p := range hub.scans {
		if p.Collection != colSets {
			continue
		}
		if p.Limit < 1 || p.Limit > ext.RecordScanLimit || p.Order != "seq_asc" {
			t.Fatalf("unbounded scan: %+v", p)
		}
		after = append(after, p.AfterSeq)
	}
	if !slices.Equal(after, []string{"0", "0", "0", "6", "6"}) {
		t.Fatalf("unexpected scan positions: %v", after)
	}
}

func TestHistoryChangesAndFailedRead(t *testing.T) {
	ctx := t.Context()
	s, other, hub := newDirectSetStrength(t)
	store := s.store.(*RecordStore)
	ex := recordTestExercise(t, store, "Row")
	q := historyQuery{id: ex.ID, location: time.UTC}
	for i, days := range []int{-2, -1, -3} {
		at := recordNow.AddDate(0, 0, days)
		if _, err := other.LogSets(ctx, []LogSetInput{{ID: SetID(fmt.Sprintf("entry-%d", i)), ExerciseID: ex.ID, At: &at, WeightKg: 20, Reps: 3}}); err != nil {
			t.Fatal(err)
		}
		h, err := store.ExerciseHistory(ctx, q)
		if err != nil || h.total != i+1 || len(h.days) != i+1 {
			t.Fatalf("after change %d: %+v, %v", i, h, err)
		}
		if i == 2 && (h.page[0].ID != "entry-1" || h.page[2].ID != "entry-2") {
			t.Fatalf("backfill order: %+v", h.page)
		}
	}
	// Corrupt the last page of a new round. The earlier page must not advance the watermark.
	for i := 3; i < 6; i++ {
		if _, err := other.LogSets(ctx, []LogSetInput{{ID: SetID(fmt.Sprintf("entry-%d", i)), ExerciseID: ex.ID, WeightKg: 20, Reps: 2}}); err != nil {
			t.Fatal(err)
		}
	}
	key := setRecordKey("entry-5")
	hub.mu.Lock()
	good := hub.records[colSets][key]
	bad := good
	bad.DataB64 = "!"
	hub.records[colSets][key] = bad
	hub.mu.Unlock()
	if _, err := store.ExerciseHistory(ctx, q); err == nil {
		t.Fatal("incomplete history accepted")
	}
	hub.mu.Lock()
	hub.records[colSets][key] = good
	hub.mu.Unlock()
	h, err := store.ExerciseHistory(ctx, q)
	if err != nil || h.total != 6 || len(h.lastSets) != 3 {
		t.Fatalf("retry: %+v, %v", h, err)
	}
}

func TestCompareDraftExerciseAndConfirmRepeat(t *testing.T) {
	ctx := t.Context()
	e := newTestEnv(t)
	id := seedWorkout(t, e)
	e.store.sets = append(e.store.sets, Set{ID: "squat", ExerciseID: "ex-squat", At: testNow.Add(-time.Minute), WorkoutID: id, WeightKg: 85, Reps: 6})
	state := stateJSON(t, pageState{Page: "strength.workout", Workout: string(id)})
	view := actionOK(t, ctx, e.strength, "en", state, "draft.repeat", nil, writeAccess()).View
	next := actionOK(t, ctx, e.strength, "en", view.State, "history.compare", map[string]string{"id": "ex-squat"}, writeAccess()).View
	if got := historyItem(t, next, "history-working").Text; got != "85.0 kg × 6" {
		t.Fatalf("comparison = %q", got)
	}
	if e.store.setCount() != 2 {
		t.Fatal("draft wrote history before confirmation")
	}
	actionOK(t, ctx, e.strength, "en", next.State, "draft.settle", nil, writeAccess())
	actionOK(t, ctx, e.strength, "en", next.State, "draft.settle", nil, writeAccess())
	if e.store.setCount() != 4 {
		t.Fatal("retry duplicated the workout")
	}
}

func TestWeeklySummaryUsesLocalDaysAndWorkoutHeaders(t *testing.T) {
	e := newTestEnv(t)
	e.strength.location = time.FixedZone("west", -8*3600)
	start := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	e.store.workouts["empty"] = Workout{ID: "empty", Start: start}
	e.store.sets = []Set{{At: start.Add(-time.Nanosecond)}, {At: start, Warmup: true}, {At: testNow}, {At: testNow.Add(time.Second)}}
	got, err := e.strength.weeklySummary(t.Context(), testNow)
	if err != nil || got != (Summary{Workouts: 1, Sets: 1, Warmups: 1, Standalone: 2}) {
		t.Fatalf("week=%+v err=%v", got, err)
	}
	v := renderOK(t, t.Context(), e.strength, "en", `{"page":"strength"}`, healthapi.NoAccess)
	for key, want := range map[string]string{"overview-sets": "1", "overview-workouts": "1", "overview-warmups": "1", "overview-standalone": "2"} {
		if got := historyItem(t, v, key).Value; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}
