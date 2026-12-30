package taskapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSlimAllowSpawnHint(t *testing.T) {
	cases := []struct {
		name         string
		readonly     bool
		underLeader  bool
		spawnedChild bool
		rolePipeline bool
		workMode     assistantwire.WorkMode
		denied       []string
		texts        []string
		doneWhen     []string
		want         bool
	}{
		{name: "routine execute leaf worker", workMode: assistantwire.WorkModeExecute, texts: []string{"Fix the bug."}, want: false},
		{name: "routine empty work mode leaf worker", texts: []string{"Inspect the regression."}, want: false},
		{name: "research worker", workMode: assistantwire.WorkModeResearch, texts: []string{"Audit logs."}, want: false},
		{name: "coordinate worker", workMode: assistantwire.WorkModeCoordinate, texts: []string{"Coordinate two subtasks."}, want: true},
		{name: "explicit task_spawn mention in prompt", workMode: assistantwire.WorkModeExecute, texts: []string{"Use task_spawn for the independent test run."}, want: true},
		{name: "explicit task_spawn mention in criteria", doneWhen: []string{"Verify via task_spawn."}, want: true},
		{name: "spawned child suppressed even when coordinate", spawnedChild: true, workMode: assistantwire.WorkModeCoordinate, want: false},
		{name: "role pipeline suppressed even when coordinate", rolePipeline: true, workMode: assistantwire.WorkModeCoordinate, want: false},
		{name: "under leader suppressed", underLeader: true, workMode: assistantwire.WorkModeCoordinate, want: false},
		{name: "readonly suppressed", readonly: true, workMode: assistantwire.WorkModeCoordinate, want: false},
		{name: "boundary denied task_spawn", workMode: assistantwire.WorkModeCoordinate, denied: []string{"task_spawn"}, want: false},
		{name: "boundary denied namespaced task_spawn", texts: []string{"Use task_spawn."}, denied: []string{"mcp__persona__task_spawn"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SlimAllowSpawnHint(tc.readonly, tc.underLeader, tc.spawnedChild, tc.rolePipeline, tc.workMode, tc.denied, tc.texts, tc.doneWhen); got != tc.want {
				t.Fatalf("SlimAllowSpawnHint = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSlimHasRepoLinks(t *testing.T) {
	cases := []struct {
		name          string
		readonly      bool
		preparedRepos int
		boundRepos    int
		texts         []string
		doneWhen      []string
		want          bool
	}{
		{name: "routine single task without bound repos", texts: []string{"Fix the handler and open a PR."}, want: false},
		{name: "prepared workspace repos", preparedRepos: 2, want: true},
		{name: "bound todo repos", boundRepos: 1, want: true},
		{name: "explicit repo tool mention in prompt", texts: []string{"Update links with todo_repository_links_add."}, want: true},
		{name: "explicit repo get mention in criteria", doneWhen: []string{"Check todo_repositories_get revision."}, want: true},
		{name: "readonly suppresses repo links even with bindings", readonly: true, preparedRepos: 2, boundRepos: 2, texts: []string{"todo_repository_links_add"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SlimHasRepoLinks(tc.readonly, tc.preparedRepos, tc.boundRepos, tc.texts, tc.doneWhen); got != tc.want {
				t.Fatalf("SlimHasRepoLinks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBuildSlimTaskHandoffAndFiles(t *testing.T) {
	entry := prompts.TaskHandoff{Language: "English", MCP: true}
	leaf := BuildSlimTaskHandoff(entry, assistantwire.WorkModeExecute, "", true, false, false, false, false, false, false, 0, 0, nil, []string{"Fix parser."}, nil)
	if leaf.AllowSpawnHint || leaf.HasRepoLinks || !leaf.DeliveryPRHint {
		t.Fatalf("leaf handoff = %+v", leaf)
	}
	coordDenied := BuildSlimTaskHandoff(entry, assistantwire.WorkModeCoordinate, "", true, false, false, false, false, false, false, 0, 2,
		&proto.BoundaryConstraints{DeniedTools: []string{"task_spawn"}}, []string{"Coordinate repos."}, nil)
	if coordDenied.AllowSpawnHint || !coordDenied.HasRepoLinks || coordDenied.DeliveryPRHint {
		t.Fatalf("coordDenied handoff = %+v", coordDenied)
	}
	if got := SlimWorkerTaskFiles("English", []string{"Inspect code."}, nil); got != prompts.RenderSlimTaskFiles("English") {
		t.Fatalf("expected slim task files, got %q", got)
	}
	if got := SlimWorkerTaskFiles("English", []string{"Export the report as a CSV file."}, nil); !strings.Contains(got, "file:") || got != prompts.RenderTaskFiles("English") {
		t.Fatalf("expected full task files, got %q", got)
	}
}
