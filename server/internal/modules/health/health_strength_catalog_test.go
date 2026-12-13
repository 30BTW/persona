package health

import (
	"encoding/json"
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
		if v := strengthCatalogEditor(e, i18n.En)[0].Value; len(keys) != 1 && v != "choose" {
			t.Errorf("%s: selected %q without a unique match", tc.name, v)
		}
	}
}

func TestStrengthCatalogPageActionsPreserveExerciseAndToolContract(t *testing.T) {
	s, d, ctx := strengthHarness(t)
	s.h.(*fakeCore).strengthAtlas = true
	e := createStrengthExercise(t, s, ctx, "stack")
	p := strengthPageState{Page: "strength.exercise", Exercise: e.ID, Days: 30, Metric: "weight"}
	key := "machine_incline_chest_press"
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
	res = strengthPageHTTP(t, s, change, "catalog_save", map[string]string{"catalog_key": "machine_pullover"}, 14)
	if res.Toast != strengthText(i18n.En, "catalog_linked") {
		t.Fatalf("change link from overview: %q", res.Toast)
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
				if err != nil || len(raw) > 20*1024 || !strings.Contains(string(raw), "2 sets recorded") ||
					!strings.Contains(string(raw), "Working sets") {
					t.Fatalf("home response: %d B, %v", len(raw), err)
				}
				t.Logf("strength.home with front and back diagram: %d B of a 20480 B test limit", len(raw))
			}
		}
	}
}
