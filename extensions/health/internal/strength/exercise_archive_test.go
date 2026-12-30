package strength

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

func TestExerciseArchiveKeepsWorkoutAndRecords(t *testing.T) {
	ctx := t.Context()
	s, restarted, _ := newDirectSetStrength(t)
	ex := recordTestExercise(t, s.store.(*RecordStore), "Bench")
	prior, current := recordNow.Add(-48*time.Hour), recordNow.Add(-time.Hour)
	if _, err := s.LogSets(ctx, []LogSetInput{
		{ID: "baseline", ExerciseID: ex.ID, WeightKg: 75, Reps: 5, At: &prior},
		{ID: "undone", ExerciseID: ex.ID, WeightKg: 120, Reps: 5, At: &prior},
	}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := s.UndoSet(ctx, "undone"); err != nil || !changed {
		t.Fatalf("undo = %v, %v", changed, err)
	}
	draft := recordTestDraft("draft-record", DraftWorkout, CardReference{}, DraftBody{Sets: []DraftSet{
		{ExerciseID: ex.ID, WeightKg: 80, Reps: 5, At: &current},
	}})
	if _, err := s.store.CreateDraft(ctx, draft); err != nil {
		t.Fatal(err)
	}
	result, err := s.Settle(ctx, SettlementCommand{DraftID: draft.ID, ExpectedRevision: 1, CommandID: "save-record", Action: SettleSave, At: current})
	if err != nil || result.Receipt == nil {
		t.Fatalf("save workout: %+v %v", result, err)
	}
	workout := result.Receipt.WorkoutID
	before, err := s.store.ListSets(ctx, SetFilter{})
	if err != nil || len(before) != 3 {
		t.Fatalf("baseline sets = %+v, %v", before, err)
	}
	detail := stateJSON(t, pageState{Page: "strength.exercise", Exercise: string(ex.ID)})
	archived := actionOK(t, ctx, s, "en", detail, "exercise.archive", nil, writeAccess())
	if !slices.Contains(allActionIDs(archived.View), "exercise.restore") {
		t.Fatal("archive did not offer restore")
	}
	if rows, err := restarted.store.ListSets(ctx, SetFilter{}); err != nil || !reflect.DeepEqual(before, rows) {
		t.Fatalf("archive changed sets: %+v, %v", rows, err)
	}
	active, err := restarted.Exercises(ctx, false)
	if err != nil || len(active) != 0 {
		t.Fatalf("active = %+v, %v", active, err)
	}
	matches, err := restarted.toolFind(ctx, "Bench")
	if err != nil || len(matches.Data.([]toolFindItem)) != 0 {
		t.Fatalf("suggested archived exercise: %+v %v", matches, err)
	}
	status, err := restarted.HealthStatus(ctx, healthapi.StatusRequest{Locale: "en", Now: recordNow})
	if err != nil || status.Value != countText("en", "status.set_one", "status.set_many", 2) {
		t.Fatalf("home status: %+v, %v", status, err)
	}
	overview := renderOK(t, ctx, restarted, "en", `{"page":"strength"}`, writeAccess())
	if overview.Sections[0].Items[0].Value != "2" || overview.Sections[0].Items[1].Value != "1" {
		t.Fatalf("weekly summary: %+v", overview.Sections[0])
	}
	history := renderOK(t, ctx, restarted, "en", stateJSON(t, pageState{Page: "strength.workout", Workout: string(workout)}), writeAccess())
	if rows := history.Sections[0].Items; len(rows) != 1 || rows[0].Title != ex.Name || rows[0].Value != formatSet(result.Sets[0]) {
		t.Fatalf("workout rows: %+v", rows)
	}
	for _, query := range []ReportQuery{{Days: 30}, {WorkoutID: workout}} {
		report, err := restarted.Report(ctx, query)
		if err != nil || len(report.Exercises) != 1 || report.Exercises[0].Name != ex.Name || report.Exercises[0].BestWeightKg != 80 || report.Exercises[0].EstimatedOneRMKg != 93.3 {
			t.Fatalf("report: %+v, %v", report, err)
		}
	}
	rc, err := restarted.WorkoutReportContext(ctx, workout)
	if err != nil || rc == nil || len(rc.Exercises) != 1 {
		t.Fatalf("workout context: %+v, %v", rc, err)
	}
	item := rc.Exercises[0]
	if item.Exercise != ex.Name || item.Previous == nil || item.Best["weight"] != 75 || len(item.Sets) != 1 || !item.Sets[0].Record {
		t.Fatalf("personal record lost: %+v", item)
	}
	input := []LogSetInput{{ID: "new-set", ExerciseID: ex.ID, WeightKg: 70, Reps: 6}}
	if _, err := restarted.LogSets(ctx, input); !errors.Is(err, ErrInvalidSet) {
		t.Fatalf("archived log: %v", err)
	}
	actionOK(t, ctx, restarted, "en", detail, "exercise.restore", nil, writeAccess())
	after, err := s.store.ListSets(ctx, SetFilter{})
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("archive/restore changed history: %+v, %v", after, err)
	}
	if _, err := s.LogSets(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteExercise(ctx, ex.ID); err != nil {
		t.Fatal(err)
	}
	req := pageRequest("en", detail, writeAccess())
	req.Action = "exercise.restore"
	if _, err := s.Action(ctx, req); err == nil {
		t.Fatal("restored deleted exercise")
	}
	if rows, err := s.store.ListSets(ctx, SetFilter{ActiveOnly: true}); err != nil || len(rows) != 0 {
		t.Fatalf("deleted sets restored: %+v %v", rows, err)
	}
}

func TestExerciseArchiveAndDeleteCopy(t *testing.T) {
	env := newTestEnv(t)
	seedWorkout(t, env)
	for _, tc := range []struct{ lang, hidden, kept string }{
		{"en", "hidden", "kept"},
		{"zh-Hans", "隐藏", "保留"}, // i18n-ignore: localized copy
		{"ja", "非表示", "残"},      // i18n-ignore: localized copy
	} {
		view := renderOK(t, t.Context(), env.strength, tc.lang, `{"page":"strength.exercise","exercise":"ex-bench"}`, writeAccess())
		found := false
		for _, action := range wire.Actions(view) {
			switch action.ID {
			case "exercise.archive":
				found = strings.Contains(action.Confirm, tc.kept)
			case "exercise.delete":
				if !found || !strings.Contains(action.Confirm, "Bench press") || !strings.Contains(action.Confirm, "1") || !strings.Contains(action.Confirm, tc.hidden) || !strings.Contains(tr(tc.lang, "toast.deleted"), tc.hidden) {
					t.Errorf("%s: archive before delete = %v, delete = %q", tc.lang, found, action.Confirm)
				}
			}
		}
		if !found || !slices.Contains(allActionIDs(view), "exercise.delete") {
			t.Errorf("%s: missing archive or delete", tc.lang)
		}
	}
}

func TestExerciseArchiveLibraryAndDraftChoices(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	draft := env.seedPageDraft("draft-in-progress")
	library := `{"page":"strength.exercises"}`
	active := actionOK(t, ctx, env.strength, "en", library, "exercise.archive", map[string]string{"id": "ex-bench"}, writeAccess()).View
	if !slices.Contains(allActionIDs(active), "exercises.archived") || slices.Contains(allActionIDs(active), "exercise.delete") {
		t.Fatalf("library actions = %v", allActionIDs(active))
	}
	for _, row := range active.Sections[0].Items {
		if row.Title == "Bench press" {
			t.Fatal("archived exercise still in active library")
		}
	}
	archived := actionOK(t, ctx, env.strength, "en", active.State, "exercises.archived", nil, writeAccess()).View
	row := archived.Sections[0].Items[0]
	if row.Title != "Bench press" || len(row.Actions) != 1 || row.Actions[0].Action.ID != "exercise.restore" {
		t.Fatalf("archived row = %+v", row)
	}
	for _, page := range []string{"strength.draft", "strength.edit"} {
		view := renderOK(t, ctx, env.strength, "en", stateJSON(t, pageState{Page: page, Draft: string(draft.ID)}), writeAccess())
		if got := exerciseChoices(view); !slices.Equal(got, []string{"ex-squat"}) {
			t.Fatalf("%s choices: %v", page, got)
		}
	}
	if _, err := env.store.SetExerciseArchived(ctx, "ex-squat", true, testNow); err != nil {
		t.Fatal(err)
	}
	legacy := renderOK(t, ctx, env.strength, "en", stateJSON(t, pageState{Page: "strength.edit", Draft: string(draft.ID)}), writeAccess())
	if len(exerciseChoices(legacy)) != 0 || !slices.Contains(allActionIDs(legacy), "cancel") {
		t.Fatal("legacy editor should remain dismissible with no active exercises")
	}
	if _, err := env.store.SetExerciseArchived(ctx, "ex-squat", false, testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := env.strength.SaveDraft(ctx, draft.ID, draft.Revision, draft.Body); !errors.Is(err, ErrInvalidSet) {
		t.Fatalf("stale draft save: %v", err)
	}
	if _, err := env.strength.Settle(ctx, settleForDraft(draft, "cmd-stale", SettleSave)); !errors.Is(err, ErrInvalidSet) {
		t.Fatalf("stale draft settlement: %v", err)
	}
	if _, err := env.strength.CreateExercise(ctx, ExerciseInput{Name: "bench press"}); !errors.Is(err, ErrExerciseNameExists) {
		t.Fatalf("archived name reused: %v", err)
	}
	if _, err := env.strength.ToolAction(ctx, ToolRequest{Action: "draft", Plan: true, Sets: []ToolSet{{Exercise: "ex-bench", Reps: 8}}}, "conv", "en"); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("archived plan: %v", err)
	}
	restored := actionOK(t, ctx, env.strength, "en", archived.State, row.Actions[0].Action.ID, row.Actions[0].Action.Values, writeAccess()).View
	if slices.Contains(allActionIDs(restored), "exercises.archived") {
		t.Fatal("empty archive link still shown")
	}
	view := actionOK(t, ctx, env.strength, "en", `{"page":"strength"}`, "draft.new", nil, writeAccess()).View
	if got := exerciseChoices(view); !slices.Equal(got, []string{"ex-squat", "ex-bench"}) {
		t.Fatalf("restored choices: %v", got)
	}
	if _, err := env.strength.Settle(ctx, settleForDraft(draft, "cmd-after-restore", SettleSave)); err != nil {
		t.Fatalf("resume prior draft: %v", err)
	}
}

func exerciseChoices(view *wire.View) []string {
	var ids []string
	for _, section := range view.Sections {
		for _, item := range section.Items {
			if item.Kind == "choice" && strings.HasPrefix(item.Name, "exercise") {
				for _, choice := range item.Choices {
					ids = append(ids, choice.Value)
				}
			}
		}
	}
	return ids
}

func TestExerciseArchiveLegacyRecordsAndStaleConfirmation(t *testing.T) {
	ctx := t.Context()
	store, hub, _ := newStrengthRecordStore(t)
	const id ExerciseID = "ex-old"
	seedRecord(t, hub, colExercises, exerciseRecordKey(id), map[string]any{"id": id, "name": "Row", "catalog_key": "row"})
	exercises, err := store.ListExercises(ctx, false)
	if err != nil || len(exercises) != 1 || !exercises[0].selectable() {
		t.Fatalf("pre-archive record: %+v, %v", exercises, err)
	}
	draft := recordTestDraft("draft-open", DraftWorkout, CardReference{}, DraftBody{Sets: []DraftSet{{ExerciseID: id, Reps: 5}}})
	if _, err := store.CreateDraft(ctx, draft); err != nil {
		t.Fatal(err)
	}
	_, checks, err := store.exerciseChecks(ctx, draft.Body)
	if err != nil || len(checks) != 1 {
		t.Fatalf("exercise revision checks: %+v, %v", checks, err)
	}
	if changed, err := store.SetExerciseArchived(ctx, id, true, recordNow); err != nil || !changed {
		t.Fatalf("archive changed=%v, err=%v", changed, err)
	}
	if err := recordio.Commit(ctx, store.hub, checks); !recordio.IsConflict(err) {
		t.Fatalf("stale confirmation guard: %v", err)
	}
	if changed, err := store.SetExerciseArchived(ctx, id, true, recordNow.Add(time.Minute)); err != nil || changed {
		t.Fatalf("repeat archive changed=%v, err=%v", changed, err)
	}
	ex, err := store.Exercise(ctx, id)
	if err != nil || ex == nil || ex.ArchivedAt == nil || !ex.ArchivedAt.Equal(recordNow) || ex.CatalogKey != "row" || ex.DeletedAt != nil {
		t.Fatalf("repeat archive: %+v, %v", ex, err)
	}
	if _, err := store.SettleDraft(ctx, settleForDraft(draft, "cmd-stale", SettleSave)); !errors.Is(err, ErrInvalidSet) {
		t.Fatalf("stale confirmation: %v", err)
	}
	if _, err := store.DeleteExercise(ctx, id, recordNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetExerciseArchived(ctx, id, false, recordNow.Add(2*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore deleted exercise: %v", err)
	}
}

func TestExerciseArchiveRestoreBeyondFirstPage(t *testing.T) {
	env := newTestEnv(t)
	for i := 0; i <= pageSetLimit; i++ {
		at := testNow.Add(time.Duration(i) * time.Minute)
		env.store.seedExercise(Exercise{ID: ExerciseID("ex-page-" + strconv.Itoa(i)), Name: "Movement " + strconv.Itoa(i), ArchivedAt: &at, CreatedAt: at})
	}
	first := actionOK(t, t.Context(), env.strength, "en", `{"page":"strength.exercises"}`, "exercises.archived", nil, writeAccess()).View
	for _, a := range wire.Actions(first) {
		if a.ID != "exercises.page" {
			continue
		}
		next := actionOK(t, t.Context(), env.strength, "en", first.State, a.ID, a.Values, writeAccess()).View
		row := next.Sections[0].Items[0]
		if row.Title != "Movement "+strconv.Itoa(pageSetLimit) || len(row.Actions) != 1 {
			t.Fatalf("unexpected second page: %+v", row)
		}
		restore := row.Actions[0].Action
		view := actionOK(t, t.Context(), env.strength, "en", next.State, restore.ID, restore.Values, writeAccess()).View
		if rows := view.Sections[0].Items; len(rows) < 3 || rows[2].Title != row.Title {
			t.Fatal("restored exercise missing in active library")
		}
		return
	}
	t.Fatal("no way to reach the last archived exercise")
}
