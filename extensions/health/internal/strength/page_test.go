package strength

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

var messageKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)+$`)

func seedWorkout(t *testing.T, env *testEnv) WorkoutID {
	t.Helper()
	draft := env.seedPageDraft("draft-history")
	result, err := env.strength.Settle(t.Context(), SettlementCommand{
		DraftID: draft.ID, CommandID: "cmd-history", Action: SettleSave,
		ExpectedRevision: 1, ExpectedCardVersion: 0, At: testNow.Add(-time.Minute),
	})
	if err != nil || result.Receipt == nil {
		t.Fatalf("seed workout: %+v %v", result, err)
	}
	return result.Receipt.WorkoutID
}

func seedPlan(env *testEnv) {
	env.store.mu.Lock()
	defer env.store.mu.Unlock()
	env.store.plans["plan-1"] = Plan{
		ID: "plan-1", Day: testNow, Revision: 1, UpdatedAt: testNow,
		Entries: []PlanEntry{{ExerciseID: "ex-bench", Sets: 3, Reps: 8}},
	}
}

func stateJSON(t *testing.T, state pageState) string {
	t.Helper()
	if state.Days == 0 {
		state.Days = 30
	}
	raw, err := encodePageState(state)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestNoAccessStripsControlsAndEveryWriteFailsClosed(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	workoutID := seedWorkout(t, env)
	open := env.seedPageDraft("draft-open")
	seedPlan(env)
	states := []string{
		`{"page":"strength"}`,
		`{"page":"strength.exercises"}`,
		`{"page":"strength.exercise","exercise":"ex-bench"}`,
		`{"page":"strength.workouts"}`,
		fmt.Sprintf(`{"page":"strength.workout","workout":%q}`, workoutID),
		`{"page":"strength.plans"}`,
		`{"page":"strength.report"}`,
		fmt.Sprintf(`{"page":"strength.report","workout":%q}`, workoutID),
		fmt.Sprintf(`{"page":"strength.draft","draft":%q}`, open.ID),
		`{"page":"strength.draft","draft":"draft-history"}`,
	}
	for _, state := range states {
		view := renderOK(t, ctx, env.strength, "en", state, healthapi.NoAccess)
		for _, id := range allActionIDs(view) {
			if isWriteAction(id) {
				t.Fatalf("NoAccess state %s contains write action %q", state, id)
			}
		}
	}

	beforeSets := env.store.setCount()
	beforeDrafts := env.store.draftCount()
	for _, action := range []string{
		"exercise.create", "exercise.update", "exercise.archive", "exercise.restore", "exercise.delete", "catalog.link",
		"draft.new", "draft.add_set", "draft.remove_set", "draft.save",
		"draft.settle", "draft.discard", "draft.warmup", "save", "discard",
	} {
		req := pageRequest("en", `{"page":"strength"}`, healthapi.NoAccess)
		req.Action = action
		_, err := env.strength.Action(ctx, req)
		var rpcErr *ext.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != wire.ErrorCodePermissionDenied {
			t.Fatalf("NoAccess Action(%s) err=%v, want permission denied", action, err)
		}
	}
	if env.store.setCount() != beforeSets || env.store.draftCount() != beforeDrafts {
		t.Fatal("denied actions changed storage")
	}
}

func TestEveryRenderedStateAndLocalePassesWireCheckView(t *testing.T) {
	langs := []string{"en", "ja", "zh-Hans"}
	for _, scenario := range []string{"empty", "populated", "offline", "nil-store"} {
		for _, lang := range langs {
			for _, writable := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s/read", scenario, lang)
				access := healthapi.NoAccess
				if writable {
					name = fmt.Sprintf("%s/%s/write", scenario, lang)
					access = writeAccess()
				}
				t.Run(name, func(t *testing.T) {
					env := newTestEnv(t)
					ctx := t.Context()
					if scenario == "nil-store" {
						strength, err := New(Options{Clock: env.clock, Locale: lang})
						if err != nil {
							t.Fatal(err)
						}
						env.strength = strength
					} else {
						if scenario == "empty" {
							env.store.mu.Lock()
							env.store.exercises = map[ExerciseID]Exercise{}
							env.store.mu.Unlock()
						} else {
							workoutID := seedWorkout(t, env)
							_ = workoutID
							env.seedPageDraft("draft-open")
							seedPlan(env)
						}
						if scenario == "offline" {
							env.catalog.unavailable = true
						}
					}
					states := []string{
						`{"page":"strength"}`,
						`{"page":"strength.exercises"}`,
						`{"page":"strength.exercise","exercise":"ex-bench"}`,
						`{"page":"strength.workouts"}`,
						`{"page":"strength.workout","workout":"workout-draft-history"}`,
						`{"page":"strength.plans"}`,
						`{"page":"strength.report","days":30}`,
						`{"page":"strength.report","days":90}`,
						`{"page":"strength.report","days":365,"workout":"workout-draft-history"}`,
						`{"page":"strength.draft","draft":"draft-open"}`,
						`{"page":"strength.draft","draft":"draft-history"}`,
						`{"page":"strength.draft","draft":"missing-draft"}`,
					}
					for _, state := range states {
						view := renderOK(t, ctx, env.strength, lang, state, access)
						assertNoMissingMessages(t, view)
					}
				})
			}
		}
	}
}

func assertNoMissingMessages(t *testing.T, view *wire.View) {
	t.Helper()
	check := func(value string) {
		if messageKeyPattern.MatchString(strings.TrimSpace(value)) {
			t.Fatalf("possibly untranslated message %q", value)
		}
	}
	check(view.Title)
	for _, section := range view.Sections {
		check(section.Title)
		for _, component := range section.Items {
			for _, value := range []string{
				component.Title, component.Subtitle, component.Text, component.Value,
				component.Detail, component.Label, component.Placeholder, component.Alt,
			} {
				check(value)
			}
			if component.Action != nil {
				check(component.Action.Confirm)
			}
			for _, rowAction := range component.Actions {
				check(rowAction.Title)
				check(rowAction.Action.Confirm)
			}
		}
	}
}

func TestEveryActionResultViewPassesWireCheckView(t *testing.T) {
	draftState := pageState{Page: "strength.draft", Draft: "draft-open", Revision: 1, Op: "op-action"}
	reportState := pageState{Page: "strength.report", Days: 30}
	cases := []struct {
		name   string
		state  pageState
		action string
		values map[string]string
	}{
		{name: "back", state: pageState{Page: "strength.exercise", Exercise: "ex-bench"}, action: "strength.back"},
		{name: "exercises", state: pageState{Page: "strength"}, action: "exercises"},
		{name: "exercise-open", state: pageState{Page: "strength.exercises"}, action: "exercise.open", values: map[string]string{"id": "ex-bench"}},
		{name: "workouts", state: pageState{Page: "strength"}, action: "workouts"},
		{name: "workout-open", state: pageState{Page: "strength.workouts"}, action: "workout.open", values: map[string]string{"id": "workout-draft-history"}},
		{name: "plans", state: pageState{Page: "strength"}, action: "plans"},
		{name: "report", state: pageState{Page: "strength"}, action: "report"},
		{name: "report-range", state: reportState, action: "report.range", values: map[string]string{"days": "90"}},
		{name: "report-workout", state: reportState, action: "report.workout", values: map[string]string{"id": "workout-draft-history"}},
		{name: "draft-open", state: pageState{Page: "strength"}, action: "draft.open", values: map[string]string{"id": "draft-open"}},
		{name: "draft-new", state: pageState{Page: "strength"}, action: "draft.new", values: map[string]string{"kind": "workout"}},
		{name: "draft-warmup", state: draftState, action: "draft.warmup", values: map[string]string{"warmup": "true"}},
		{name: "draft-add-set", state: draftState, action: "draft.add_set", values: map[string]string{"exercise": "ex-squat", "weight": "80", "reps": "5"}},
		{name: "draft-remove-set", state: draftState, action: "draft.remove_set", values: map[string]string{"index": "0"}},
		{name: "draft-save", state: draftState, action: "draft.save"},
		{name: "draft-settle", state: draftState, action: "draft.settle"},
		{name: "draft-discard", state: draftState, action: "draft.discard"},
		{name: "exercise-create", state: pageState{Page: "strength.exercises"}, action: "exercise.create", values: map[string]string{"new_exercise": "New movement"}},
		{name: "exercise-update", state: pageState{Page: "strength.exercise", Exercise: "ex-bench"}, action: "exercise.update", values: map[string]string{"id": "ex-bench", "name": "Bench press updated"}},
		{name: "exercise-delete", state: pageState{Page: "strength.exercise", Exercise: "ex-bench"}, action: "exercise.delete", values: map[string]string{"id": "ex-bench"}},
		{name: "catalog-link", state: pageState{Page: "strength.exercise", Exercise: "ex-bench"}, action: "catalog.link", values: map[string]string{"id": "ex-bench", "key": "dumbbell_bench_press", "expected": "barbell_bench_press"}},
	}
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		for _, tc := range cases {
			t.Run(lang+"/"+tc.name, func(t *testing.T) {
				env := newTestEnv(t)
				seedWorkout(t, env)
				env.seedPageDraft("draft-open")
				seedPlan(env)
				state := stateJSON(t, tc.state)
				result := actionOK(t, t.Context(), env.strength, lang, state, tc.action, tc.values, writeAccess())
				if result.View == nil {
					t.Fatal("action returned no view")
				}
				assertNoMissingMessages(t, result.View)
			})
		}
	}
}

func TestWorkoutCardPreviewAndFallbackByLocale(t *testing.T) {
	env := newTestEnv(t)
	at := testNow.AddDate(0, 0, -1)
	sets := []DraftSet{{ExerciseID: "ex-bench", WeightKg: 42.75, Reps: 8, Warmup: true, At: &at}}
	for range 5 {
		sets = append(sets, DraftSet{ExerciseID: "ex-bench", WeightKg: 60, Reps: 10, At: &at})
	}
	sets = append(sets, DraftSet{ExerciseID: "ex-squat", WeightKg: 70, Reps: 5, At: &at})
	draft := env.seedCardDraft("draft-card-view", sets...)
	for _, tc := range []struct{ lang, title, save, count, editPath string }{
		{"en", "Workout draft", "Confirm and save", "7 sets", "Health → Strength → Open drafts"},
		{"ja", "ワークアウトの下書き", "確認して保存", "7セット", "ヘルス → 筋力 → 開いている下書き"}, // i18n-ignore: expected localized UI
		{"zh-Hans", "锻炼草稿", "确认并保存", "7 组", "健康 → 力量 → 未完成草稿"},        // i18n-ignore: expected localized UI
	} {
		t.Run(tc.lang, func(t *testing.T) {
			view, err := env.strength.CardView(t.Context(), draft.ID, tc.lang)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			card, err := wire.ParseAssistantView(raw)
			if err != nil {
				t.Fatalf("invalid assistant card: %v", err)
			}
			if card.Title != tc.title {
				t.Errorf("title = %q, want %q", card.Title, tc.title)
			}
			for _, value := range []string{tc.title, tc.count, tc.editPath, "2026-12-22", "Bench press", "42.75 kg × 8",
				tr(tc.lang, "set.warmup"), tr(tc.lang, "card.preview_more", "shown", 6, "total", 7)} {
				if !strings.Contains(card.Fallback, value) {
					t.Errorf("fallback %q is missing %q", card.Fallback, value)
				}
			}
			if rows := toolDraftRows(card, "card"); len(rows) != 6 || strings.Contains(card.Fallback, "Back squat") {
				t.Errorf("preview rows = %q, fallback = %q", rows, card.Fallback)
			}
			actions := wire.Actions(card)
			if len(actions) != 2 || actions[0].ID != "save" || actions[0].Reply != tc.save || actions[0].Confirm != "" ||
				actions[1].ID != "discard" || actions[1].Reply == "" || actions[1].Confirm == "" {
				t.Fatalf("unexpected assistant card actions: %s", raw)
			}
			for _, action := range actions {
				if action.Submit || len(action.Values) != 0 || action.Push != nil || action.Open != "" {
					t.Errorf("%s includes unsupported settlement fields: %+v", action.ID, action)
				}
			}
		})
	}
}

func TestInvalidStateAndUnavailableStore(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	for _, raw := range []string{
		`{"page":"strength.future"}`,
		`{"page":"strength.exercise"}`,
		`{"page":"strength.draft"}`,
		`{"page":`,
		strings.Repeat(" ", healthapi.MaxStateBytes+1),
	} {
		if _, err := env.strength.Render(ctx, pageRequest("en", raw, writeAccess())); !errors.Is(err, healthapi.ErrInvalidState) {
			t.Fatalf("state %q err=%v, want invalid state", raw, err)
		}
	}

	strength, err := New(Options{Clock: env.clock})
	if err != nil {
		t.Fatal(err)
	}
	view := renderOK(t, ctx, strength, "en", `{"page":"strength"}`, writeAccess())
	if !viewContains(view, "data is unavailable") {
		t.Fatalf("unavailable view = %+v", view)
	}
	req := pageRequest("en", `{"page":"strength"}`, writeAccess())
	req.Action = "draft.new"
	if _, err := strength.Action(ctx, req); err == nil {
		t.Fatal("write with nil store succeeded")
	}
}

// dispatchLikeHealthRoot mirrors the small gate in extensions/health/home.go:
// generic back/home is consumed before feature dispatch, while every other
// action reaches the registered area through healthapi.ParseRoute.
func dispatchLikeHealthRoot(t *testing.T, env *testEnv, registry *healthapi.Registry, state, action string) (*wire.View, error) {
	t.Helper()
	if action == "back" || action == "home" {
		return &wire.View{Title: "Health home"}, nil
	}
	route, err := healthapi.ParseRoute(state)
	if err != nil {
		return nil, err
	}
	feature, ok := registry.Feature(route.Area)
	if !ok || feature.Page == nil {
		return nil, fmt.Errorf("no feature for %s", route.Area)
	}
	req := pageRequest("en", state, writeAccess())
	req.Action = action
	if writer, ok := feature.Page.(healthapi.WritePage); ok {
		if capability, write := writer.WriteCapability(action); write && !req.Can(capability) {
			return nil, errors.New("permission denied")
		}
	}
	result, err := feature.Page.Action(t.Context(), req)
	if err != nil {
		return nil, err
	}
	return result.View, nil
}

func TestStrengthBackReachesApplyBackThroughRootDispatch(t *testing.T) {
	env := newTestEnv(t)
	registry := healthapi.NewRegistry()
	if err := registry.Register(env.strength.Feature()); err != nil {
		t.Fatal(err)
	}
	state := `{"page":"strength.exercise","exercise":"ex-bench"}`
	view := renderOK(t, t.Context(), env.strength, "en", state, writeAccess())
	var backID string
	for _, section := range view.Sections {
		if section.Key != "back" {
			continue
		}
		for _, component := range section.Items {
			if component.Action != nil {
				backID = component.Action.ID
			}
		}
	}
	if backID != "strength.back" {
		t.Fatalf("back action = %q, want strength.back", backID)
	}

	dispatched, err := dispatchLikeHealthRoot(t, env, registry, state, backID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := parsePageState(dispatched.State)
	if err != nil {
		t.Fatal(err)
	}
	if next.Page != "strength.exercises" {
		t.Fatalf("feature back reached %q, want strength.exercises", next.Page)
	}

	generic, err := dispatchLikeHealthRoot(t, env, registry, state, "back")
	if err != nil {
		t.Fatal(err)
	}
	if generic.Title != "Health home" {
		t.Fatalf("generic back was not intercepted by the simulated root: %q", generic.Title)
	}
}

func TestDraftExerciseChoicesAreSortedBeforeTruncation(t *testing.T) {
	env := newTestEnv(t)
	for i := 0; i < pageSetLimit+5; i++ {
		env.store.seedExercise(Exercise{
			ID:   ExerciseID(fmt.Sprintf("ex-choice-%02d", i)),
			Name: fmt.Sprintf("Movement %02d", pageSetLimit+5-i),
		})
	}
	env.seedPageDraft("draft-sorted-choices")
	state := stateJSON(t, pageState{Page: "strength.draft", Draft: "draft-sorted-choices", Revision: 1, Op: "op-sorted"})

	all, err := env.store.ListExercises(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Name != all[j].Name {
			return all[i].Name < all[j].Name
		}
		return all[i].ID < all[j].ID
	})
	want := make([]string, 0, pageSetLimit)
	for _, exercise := range all {
		if len(want) == pageSetLimit {
			break
		}
		want = append(want, string(exercise.ID))
	}

	var first []string
	for render := 0; render < 8; render++ {
		view := renderOK(t, t.Context(), env.strength, "en", state, writeAccess())
		var got []string
		for _, section := range view.Sections {
			for _, component := range section.Items {
				if component.Type == "field" && component.Name == "exercise" {
					for _, choice := range component.Choices {
						got = append(got, choice.Value)
					}
				}
			}
		}
		if len(got) != len(want) {
			t.Fatalf("choice count = %d, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("choice %d = %q, want %q", i, got[i], want[i])
			}
		}
		if first == nil {
			first = append([]string(nil), got...)
		} else {
			for i := range first {
				if got[i] != first[i] {
					t.Fatalf("render %d choice order drifted at %d", render, i)
				}
			}
		}
	}
}

func TestRecentExerciseSetsCountOnlyActiveRowsAgainstLimit(t *testing.T) {
	env := newTestEnv(t)
	env.store.mu.Lock()
	for i := 0; i < 12; i++ {
		set := Set{
			ID: SetID(fmt.Sprintf("recent-%02d", i)), ExerciseID: "ex-bench",
			WeightKg: 60, Reps: 10, At: testNow.Add(-time.Duration(i) * time.Hour),
			Seq: int64(i + 1), CreatedAt: testNow,
		}
		if i < 2 {
			deleted := testNow
			set.DeletedAt = &deleted
		}
		env.store.sets = append(env.store.sets, set)
	}
	env.store.mu.Unlock()

	active, err := env.store.ListSets(t.Context(), SetFilter{ExerciseID: "ex-bench", ActiveOnly: true, Limit: 10})
	if err != nil || len(active) != 10 {
		t.Fatalf("active recent sets = %d err=%v", len(active), err)
	}
	for _, set := range active {
		if set.DeletedAt != nil {
			t.Fatal("ActiveOnly returned a tombstone")
		}
	}
	view := renderOK(t, t.Context(), env.strength, "en",
		`{"page":"strength.exercise","exercise":"ex-bench"}`, healthapi.NoAccess)
	recentRows := 0
	for _, section := range view.Sections {
		if section.Key != "recent" {
			continue
		}
		for _, component := range section.Items {
			if len(component.Key) >= len("exercise-set-") && component.Key[:len("exercise-set-")] == "exercise-set-" {
				recentRows++
			}
		}
	}
	if recentRows != 10 {
		t.Fatalf("rendered recent rows = %d, want 10 active rows", recentRows)
	}
}
