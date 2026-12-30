package book

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/db"
)

func TestEffectiveItemType(t *testing.T) {
	cases := []struct {
		name         string
		todo         Todo
		hasRepoLinks bool
		want         string
	}{
		{
			name: "plain personal reminder", todo: Todo{ID: "t1", Title: "Buy coffee"}, want: db.ItemTypePersonal,
		},
		{
			name: "explicit personal overrides task signals",
			todo: Todo{ID: "t2", Title: "Personal note", ItemType: db.ItemTypePersonal, Origin: "conv_1", PlanID: "plan_1"},
			want: db.ItemTypePersonal,
		},
		{
			name: "explicit task overrides plain personal", todo: Todo{ID: "t3", Title: "Milestone rollup", ItemType: db.ItemTypeTask},
			want: db.ItemTypeTask,
		},
		{
			name: "inferred task from bound agent",
			todo: Todo{ID: "t4", Title: "Work", Agents: []TodoAgent{{MachineID: "m1", SessionID: "s1"}}}, want: db.ItemTypeTask,
		},
		{
			name: "inferred task from plan_id", todo: Todo{ID: "t5", Title: "Planned", PlanID: "plan_42"}, want: db.ItemTypeTask,
		},
		{
			name: "inferred task from supervision done_when",
			todo: Todo{ID: "t6", Title: "Criteria", Supervision: &Supervision{DoneWhen: []string{"tests pass"}}}, want: db.ItemTypeTask,
		},
		{
			name: "inferred task from supervisor",
			todo: Todo{ID: "t7", Title: "Supervised", Supervision: &Supervision{Supervisor: "lead_1"}}, want: db.ItemTypeTask,
		},
		{
			name: "inferred task from brief done_when",
			todo: Todo{ID: "t8", Title: "Briefed", Brief: &briefs.TaskBrief{DoneWhen: []string{"merged"}}}, want: db.ItemTypeTask,
		},
		{
			name: "inferred task from part_of", todo: Todo{ID: "t9", Title: "Subtask", PartOf: "todo_parent"}, want: db.ItemTypeTask,
		},
		{
			name: "inferred task from origin", todo: Todo{ID: "t10", Title: "From chat", Origin: "conv_main"}, want: db.ItemTypeTask,
		},
		{
			name: "inferred task from repository binding", todo: Todo{ID: "t11", Title: "Repo bound"}, hasRepoLinks: true,
			want: db.ItemTypeTask,
		},
		{
			name: "inferred task from kind=task", todo: Todo{ID: "t12", Title: "Explicit kind", Kind: db.ItemTypeTask},
			want: db.ItemTypeTask,
		},
		{
			name: "concern without task signals resolves to personal without mutating kind",
			todo: Todo{ID: "t13", Title: "Watch deployment", Kind: db.KindConcern}, want: db.ItemTypePersonal,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectiveItemType(tc.todo, tc.hasRepoLinks); got != tc.want {
				t.Fatalf("EffectiveItemType(%+v, %t) = %q, want %q", tc.todo, tc.hasRepoLinks, got, tc.want)
			}
		})
	}
}
