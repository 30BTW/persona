package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/settings/prvalidation"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func cleanCriterionArtifacts(t Todo, callerMachine string, input []assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error) {
	return cleanCriterionArtifactsForSession(t, callerMachine, "", input, prvalidation.Settings{})
}

func cleanCriterionArtifactsForSession(t Todo, callerMachine, callerSession string, input []assistantwire.CriterionArtifact, prVal prvalidation.Settings) ([]assistantwire.CriterionArtifact, error) {
	baseDir := taskapp.ResolveAgentArtifactBase(callerMachine, callerSession, len(t.Agents), func(i int) (string, string, string, bool) {
		a := t.Agents[i]
		return a.MachineID, a.SessionID, a.Cwd, a.DismissedAt == nil && a.ReleasedAt == nil
	})
	return taskapp.CleanCriterionArtifactsWithBase(input, wireids.MachineID(callerMachine), baseDir, func(a *assistantwire.CriterionArtifact) error {
		m := todobook.CiPRURL.FindStringIndex(a.URL)
		return prVal.ValidateCriterionPR(a, m != nil && m[0] == 0, func(u string) string {
			f, _ := todobook.TodoObservedPRState(t, u)
			return f.HeadOID
		})
	}, func(machine wireids.MachineID) bool {
		return slices.ContainsFunc(t.Agents, func(agent TodoAgent) bool { return agent.MachineID == string(machine) && agent.DismissedAt == nil })
	})
}
