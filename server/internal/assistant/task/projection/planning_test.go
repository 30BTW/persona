package projection

import (
	"fmt"
	"slices"
	"testing"

	"pgregory.net/rapid"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPlanningVisibilityProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		visibility := rapid.SliceOfN(rapid.Bool(), 0, 32).Draw(t, "visible")
		var ids, shown []string
		var all, blockers []w.TaskPrerequisiteID
		var after []w.TaskID
		for i, ok := range visibility {
			id := fmt.Sprintf("todo_%d", i)
			ids = append(ids, id)
			all = append(all, w.TaskPrerequisiteID(id))
			if ok {
				shown = append(shown, id)
				after = append(after, w.TaskID(id))
				blockers = append(blockers, w.TaskPrerequisiteID(id))
			} else {
				blockers = append(blockers, "")
			}
		}
		p := Planning("", ids, ids, false)
		p.DependenciesComplete = rapid.Bool().Draw(t, "readComplete")
		for _, id := range ids {
			p.Lineage = append(p.Lineage, PlanningLink(id, ids[0], ids[len(ids)-1]))
		}
		project := ShownTo(true, shown, func(id string) string { return id })
		summary := w.TaskSummary{PartOf: "todo_0", StoryProgress: &w.TaskStoryProgress{Criterion: "Review"}}
		plain := project(summary)
		summary.Planning = p
		planned := project(summary)
		got := planned.Planning
		planned.Planning = nil
		if planned != plain {
			t.Fatal("planning changed the extension summary")
		}
		if got.After == nil || got.Agents == nil || got.PrerequisiteBlockers == nil || !slices.Equal(got.After, after) ||
			got.DependenciesComplete != (p.DependenciesComplete && len(ids) == len(shown)) || !slices.Equal(got.PrerequisiteBlockers, blockers) ||
			len(got.Lineage) != len(shown) || !slices.Equal(p.PrerequisiteBlockers, all) || len(p.After) != len(ids) {
			t.Fatalf("visibility %v: got %+v, source %+v", visibility, got, p)
		}
		for i, l := range got.Lineage {
			if string(l.TodoID) != shown[i] || (l.Continues != "") != visibility[0] || (l.SupersededBy != "") != visibility[len(ids)-1] {
				t.Fatalf("unexpected lineage %+v for %v", l, visibility)
			}
		}
	})
}
