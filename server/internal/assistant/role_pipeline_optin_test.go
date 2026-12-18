//go:build !assistant_shard || assistant_task

package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestRolePipelineOptInAtPlanStart(t *testing.T) {
	on, off := true, false
	request := &assistantwire.RolePipelinePlanSpec{Enabled: true, Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "Investigate retries."},
		{Role: "@review", Prompt: "Check the findings."},
	}}
	for _, tc := range []struct {
		name string
		labs *bool
		spec *assistantwire.RolePipelinePlanSpec
		want bool
	}{
		{"fresh settings", nil, request, false},
		{"disabled since planning", &off, request, false},
		{"no pipeline requested", &on, nil, false},
		{"single agent", &on, &assistantwire.RolePipelinePlanSpec{}, false},
		{"explicit stages", &on, request, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := &pipelinePlanStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}, rp: newPipelineTestStore()}
			s, f := newQuietServiceOn(t, st)
			seedModelRoles(t, s, testModelRoles())
			if tc.labs != nil {
				enablePipelineOffline(t, s)
			}
			plan := &TaskPlan{ID: "plan_opt_in", Conversation: "conv1", State: planOpen, Tasks: []PlanTask{{
				Title: "Trace a retry", Prompt: "Trace the retry path.", Machine: "box", Cwd: "/code/app",
				Readonly: true, Permission: "plan", RolePipeline: tc.spec,
			}}}
			if err := s.savePlan(ctx, plan); err != nil {
				t.Fatal(err)
			}
			setSettings(t, s, func(v *Settings) { v.CollaborationRoles = tc.labs })
			if _, err := s.startPlan(ctx, plan.ID, nil, false); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "one linked agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
			task := onlyTodo(s)
			// Inspect the store even when the disabled API would hide a pipeline.
			rows, err := st.TodoRolePipelines(ctx, []string{task.ID})
			if err != nil || (len(rows) != 0) != tc.want {
				t.Fatalf("pipeline present = %v, want %v, err = %v", len(rows) != 0, tc.want, err)
			}
			if starts := startsOf(f); len(starts) != 1 {
				t.Fatalf("got %d starts, want one", len(starts))
			}
		})
	}
}
