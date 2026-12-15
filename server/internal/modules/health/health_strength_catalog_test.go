package health

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestStrengthCatalogMatchesEquipmentAndMovement(t *testing.T) {
	for _, tc := range []struct {
		name, equipment string
		aliases, want   []string
	}{
		{"固定器械上斜推胸", "", nil, []string{"machine_incline_chest_press"}},        // i18n-ignore
		{" 上斜推胸 ", "dumbbell", nil, []string{"dumbbell_incline_bench_press"}}, // i18n-ignore
		{"上斜哑铃卧推", "machine", nil, nil},                                       // i18n-ignore
		{"Incline  BARBELL bench press", "", nil, []string{"barbell_incline_bench_press"}},
		{"Incline press", "barbell", nil, []string{"barbell_incline_bench_press"}},
		{"Gym machine A", "machine", []string{"incline machine chest press"}, []string{"machine_incline_chest_press"}},
		{"坐姿器械下压", "machine", nil, []string{"machine_seated_triceps_dip", "machine_pullover"}}, // i18n-ignore
		{"坐姿腿弯举", "machine", nil, []string{"machine_seated_leg_curl"}},                         // i18n-ignore
		{"Seated Leg Curl Machine", "", nil, []string{"machine_seated_leg_curl"}},
		{"シーテッドレッグカール", "machine", nil, []string{"machine_seated_leg_curl"}},
		{"坐姿夹腿机", "machine", nil, []string{"machine_hip_adduction"}}, // i18n-ignore
		{"Hip Adduction", "", nil, []string{"machine_hip_adduction"}},
		{"Seated Adductor Machine", "machine", nil, []string{"machine_hip_adduction"}},
		{"ヒップアダクションマシン", "machine", nil, []string{"machine_hip_adduction"}},
		{"绳索单臂侧平举", "cable", nil, []string{"cable_single_arm_lateral_raise"}}, // i18n-ignore
		{"Single-Arm Cable Lateral Raise", "", nil, []string{"cable_single_arm_lateral_raise"}},
		{"片手ケーブルサイドレイズ", "cable", nil, []string{"cable_single_arm_lateral_raise"}},
		{"哑铃侧平举", "dumbbell", nil, []string{"dumbbell_lateral_raise"}}, // i18n-ignore
		{"Dumbbell Lateral Raise", "", nil, []string{"dumbbell_lateral_raise"}},
		{"ダンベルサイドレイズ", "dumbbell", nil, []string{"dumbbell_lateral_raise"}},
		{"蝴蝶机夹胸", "machine", nil, []string{"machine_chest_fly"}}, // i18n-ignore
		{"Pec Deck", "", nil, []string{"machine_chest_fly"}},
		{"Machine Chest Fly", "machine", nil, []string{"machine_chest_fly"}},
		{"ペックデックフライ", "machine", nil, []string{"machine_chest_fly"}},
		{"坐姿腿举", "machine", nil, []string{"machine_leg_press", "machine_horizontal_leg_press"}}, // i18n-ignore
		{"Seated Leg Press", "", nil, []string{"machine_leg_press", "machine_horizontal_leg_press"}},
		{"Leg Press", "machine", nil, []string{"machine_leg_press", "machine_horizontal_leg_press"}},
		{"45度レッグプレス", "machine", nil, []string{"machine_leg_press"}},
		{"水平坐姿腿举", "machine", nil, []string{"machine_horizontal_leg_press"}}, // i18n-ignore
		{"Wide Overhand Lat Pulldown", "cable", nil, []string{"cable_lat_pulldown"}},
		{"窄握高位下拉", "cable", nil, []string{"cable_close_grip_lat_pulldown", "cable_v_bar_lat_pulldown"}}, // i18n-ignore
		{"窄握正手高位下拉", "cable", nil, []string{"cable_close_grip_lat_pulldown"}},                           // i18n-ignore
		{"アンダーグリップラットプルダウン", "cable", nil, []string{"cable_underhand_lat_pulldown"}},
		{"V-Bar Pulldown", "cable", nil, []string{"cable_v_bar_lat_pulldown"}},
		{"平板卧推", "", nil, []string{"barbell_bench_press", "dumbbell_bench_press"}}, // i18n-ignore
		{"ミディアムグリップベンチプレス", "barbell", nil, []string{"barbell_bench_press"}},
		{"Close-Grip Bench Press", "barbell", nil, []string{"barbell_close_grip_bench_press"}},
		{"对握哑铃卧推", "dumbbell", nil, []string{"dumbbell_neutral_grip_bench_press"}},             // i18n-ignore
		{"侧平举", "", nil, []string{"cable_single_arm_lateral_raise", "dumbbell_lateral_raise"}}, // i18n-ignore
		{"Lateral Raise", "dumbbell", nil, []string{"dumbbell_lateral_raise"}},
		{"Side raise", "", []string{"Single-arm cable lateral raise", "Dumbbell lateral raise"}, []string{"cable_single_arm_lateral_raise", "dumbbell_lateral_raise"}},
		{"Single-Arm Cable Lateral Raise", "dumbbell", nil, nil},
		{"Cable Seated Lateral Raise", "cable", nil, nil},
		{"Lying Leg Curl", "machine", nil, nil},
		{"Hip Abduction", "machine", nil, nil},
		{"Cable Hip Adduction", "cable", nil, nil},
		{"Reverse Pec Deck", "machine", nil, nil},
		{"My gym opens here", "machine", nil, nil},
	} {
		e := assistantwire.StrengthExercise{Name: tc.name, Aliases: tc.aliases, Equipment: tc.equipment}
		var keys []string
		for _, entry := range strengthCatalogCandidates(e) {
			keys = append(keys, entry.key)
		}
		if !slices.Equal(keys, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, keys, tc.want)
		}
		selected := "choose"
		if len(tc.want) == 1 {
			selected = tc.want[0]
		}
		if v := strengthCatalogEditor(e, i18n.En)[0].Value; v != selected {
			t.Errorf("%s: selected %q, want %q", tc.name, v, selected)
		}
	}
}

func TestStrengthCatalogMatchesLocalizedNames(t *testing.T) {
	for _, key := range []string{
		"machine_seated_leg_curl", "machine_hip_adduction", "cable_single_arm_lateral_raise",
		"dumbbell_lateral_raise", "machine_chest_fly", "machine_horizontal_leg_press", "machine_leg_press",
		"cable_close_grip_lat_pulldown", "cable_underhand_lat_pulldown", "cable_v_bar_lat_pulldown",
		"barbell_close_grip_bench_press", "dumbbell_neutral_grip_bench_press",
	} {
		entry, ok := strengthCatalogByKey(key)
		if !ok {
			t.Fatalf("missing exercise %s", key)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Lang("ja")} {
			name := strengthText(lang, "catalog_"+key)
			matches := strengthCatalogCandidates(assistantwire.StrengthExercise{Name: name, Equipment: entry.equipment})
			if len(matches) != 1 || matches[0].key != key {
				t.Errorf("%s/%s: %q matched %v", key, lang, name, matches)
			}
		}
	}
}

func TestStrengthCatalogPageActionsPreserveExerciseAndToolContract(t *testing.T) {
	s, d, ctx := strengthHarness(t)
	s.h.(*fakeCore).strengthAtlas = true
	e := createStrengthExercise(t, s, ctx, "stack")
	p := strengthPageState{Page: "strength.exercise", Exercise: e.ID, Days: 30, Metric: "weight"}
	key := "machine_seated_leg_curl"
	if _, err := d.HealthStrengthSetAdd(ctx, []assistantwire.StrengthSet{
		{ID: healthIntakeUUID("linked-exercise-history"), ExerciseID: e.ID, At: time.Now().Add(-time.Minute), Weight: 40, Reps: 8},
	}); err != nil {
		t.Fatal(err)
	}
	filter := assistantwire.StrengthSetFilter{Exercise: e.ID}
	history, err := d.HealthStrengthSets(ctx, filter)
	if err != nil || len(history) != 1 {
		t.Fatalf("original history: %+v, %v", history, err)
	}
	open := func(p strengthPageState) strengthPageState {
		return strengthState(t, strengthPageHTTP(t, s, p, "catalog_edit:"+e.ID, nil, 14))
	}
	values := map[string]string{"catalog_key": key}
	stale := open(p)
	strengthPageHTTP(t, s, open(p), "catalog_save", values, 14)
	if _, err := strengthCall(s, ctx, `{"action":"update","id":"`+e.ID+`","setting":"Seat 4"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := strengthCall(s, ctx, `{"action":"update","id":"`+e.ID+`","catalog_key":"barbell_bench_press"}`); err == nil {
		t.Fatal("the strict model tool accepted catalog_key")
	}
	if out, err := strengthCall(s, ctx, `{"action":"find","q":"seat press"}`); err != nil || !strings.Contains(out, e.ID) {
		t.Fatalf("personal alias lookup: %s, %v", out, err)
	}
	res := strengthPageHTTP(t, s, stale, "catalog_save", map[string]string{"catalog_key": "barbell_bench_press"}, 14)
	if res.Toast != strengthText(i18n.En, "catalog_changed") {
		t.Fatalf("stale edit: %q", res.Toast)
	}
	es, err := d.HealthStrengthExercises(ctx, false)
	if err != nil || len(es) != 1 || es[0].ID != e.ID || es[0].CatalogKey != key || es[0].Setting != "Seat 4" || es[0].WeightRule != "stack" {
		t.Fatalf("stored exercise: %+v, %v", es, err)
	}

	overview := strengthPageState{Page: "strength.overview", Manage: true, Days: 30, Metric: "weight"}
	change := open(overview)
	res = strengthPageHTTP(t, s, change, "catalog_save", map[string]string{"catalog_key": "machine_horizontal_leg_press"}, 14)
	if res.Toast != strengthText(i18n.En, "catalog_linked") {
		t.Fatalf("change link from overview: %q", res.Toast)
	}
	changed, err := d.HealthStrengthExercises(ctx, false)
	if err != nil || len(changed) != 1 || changed[0].ID != e.ID || changed[0].Equipment != e.Equipment ||
		changed[0].CatalogKey != "machine_horizontal_leg_press" || changed[0].WeightRule != "stack" || changed[0].Setting != "Seat 4" {
		t.Fatalf("relink changed personal exercise data: %+v, %v", changed, err)
	}
	for _, version := range []int{5, 15} {
		detail := strengthPageHTTP(t, s, p, "", nil, version)
		raw, err := json.Marshal(detail.View)
		if err != nil || !strings.Contains(string(raw), "40 kg × 8") ||
			!strings.Contains(string(raw), strengthText(i18n.En, "catalog_horizontal_leg_press_description")) {
			t.Fatalf("v%d lost the text description or history: %v", version, err)
		}
	}
	res = strengthPageHTTP(t, s, open(overview), "catalog_unlink", nil, 14)
	if res.Toast != strengthText(i18n.En, "catalog_unlinked") {
		t.Fatalf("remove the link: %q", res.Toast)
	}
	res = strengthPageHTTP(t, s, open(p), "catalog_cancel", nil, 14)
	es, err = d.HealthStrengthExercises(ctx, false)
	if strengthState(t, res).CatalogEdit != nil || err != nil || len(es) != 1 || es[0].CatalogKey != "" || es[0].Setting != "Seat 4" {
		t.Fatalf("cancel should preserve the unlinked exercise: %+v, %v", es, err)
	}
	if after, err := d.HealthStrengthSets(ctx, filter); err != nil || !reflect.DeepEqual(after, history) {
		t.Fatalf("relink or unlink changed history: before %+v, after %+v, %v", history, after, err)
	}
}

func TestStrengthMuscleDiagramContractAndHomeSize(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	workout := "latest"
	e := assistantwire.StrengthExercise{
		ID: healthIntakeUUID("catalog-diagram"), Name: "Incline press A", Setting: "Seat 4",
		Primary: []string{"Pecs", "chest", "Custom muscle"}, Secondary: []string{"胸部", "triceps"}, // i18n-ignore
	}
	primary, secondary := strengthMuscleGroups(e)
	if !slices.Equal(primary, []string{"chest", "Custom muscle"}) || !slices.Equal(secondary, []string{"triceps"}) {
		t.Fatalf("personal muscle conflict: %v / %v", primary, secondary)
	}
	rows := []assistantwire.StrengthSet{
		{ID: healthIntakeUUID("working"), At: now, ExerciseID: e.ID, Weight: 40, Reps: 8, WorkoutID: &workout},
		{ID: healthIntakeUUID("warmup"), At: now.Add(-time.Minute), ExerciseID: e.ID, Weight: 20, Reps: 10, Warmup: true, WorkoutID: &workout},
		{ID: healthIntakeUUID("undone"), At: now.Add(-2 * time.Minute), ExerciseID: e.ID, Weight: 10, Reps: 10, WorkoutID: &workout, DeletedAt: &now},
	}
	pathSyntax := regexp.MustCompile(`^(M-?\d+ -?\d+l(?:-?\d+ -?\d+)(?: -?\d+ -?\d+)*z?)+$`)
	tokens := regexp.MustCompile(`[Mlz]|-?\d+`)
	for _, page := range []string{"strength.home", "strength.overview", "strength.exercise"} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.Lang("zh-Hans"), i18n.Lang("ja")} {
			p := strengthPageState{Page: page, Exercise: e.ID, Days: 30, Metric: "weight"}
			view := drawStrengthPage(p, []assistantwire.StrengthExercise{e}, rows, nil, nil, now, time.UTC, lang, 14, true)
			if err := wire.CheckView(&view); err != nil {
				t.Fatalf("%s/%s: %v", page, lang, err)
			}
			found := false
			for _, section := range view.Sections {
				for _, item := range section.Items {
					if item.Type == wire.ComponentDiagram {
						found = true
						if err := wire.CheckDiagram(&item); err != nil || len(item.DiagramNodes) != len(strengthMusclePaths) {
							t.Fatalf("invalid diagram: %v", err)
						}
						for i, n := range item.DiagramNodes {
							if !pathSyntax.MatchString(n.D) || len(tokens.FindAllString(n.D, -1)) >= 1024 {
								t.Fatalf("path %d does not fit the Apple SVG parser", i)
							}
							switch strengthMusclePaths[i].Muscle {
							case "chest":
								if n.FillColor == nil || string(*n.FillColor) != `"blue"` || n.StrokeColor != nil {
									t.Fatal("primary muscle must have solid fill and no secondary outline")
								}
							case "triceps":
								if (n.StrokeColor != nil) != (page != "strength.overview") {
									t.Fatal("only non-weekly diagrams should draw secondary muscles")
								}
							}
						}
					}
					if page == "strength.home" && item.Type == "chart" && item.Series[0].Points[6].Value != 1 {
						t.Fatal("the bar includes a warm-up or an undone set")
					}
				}
			}
			if !found {
				t.Fatalf("%s/%s has no diagram", page, lang)
			}
			if page == "strength.home" && lang == i18n.En {
				raw, err := json.Marshal(wire.ActionResult{View: &view})
				if err != nil || len(raw) > 20*1024 {
					t.Fatalf("home response: %d B, %v", len(raw), err)
				}
				if summary := view.Sections[0].Items[0].Text; !strings.Contains(summary, "All sets: 2 · Working sets: 1 · Warm-up sets: 1") {
					t.Fatalf("unexpected home summary: %q", summary)
				}
				t.Logf("strength.home with front and back diagram: %d B of a 20480 B test limit", len(raw))
			}
		}
	}
}
