package projection

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Planning copies dependencies from the same read as the summary. Blockers include
// the manager's request gate decisions, which cannot be inferred from After.
func Planning(notes string, after, blockers []string, accepted bool) *assistantwire.TaskPlanning {
	p := &assistantwire.TaskPlanning{
		Notes: notes, After: make([]assistantwire.TaskID, len(after)), Agents: []assistantwire.TaskPlanningAgent{},
		PrerequisiteBlockers: make([]assistantwire.TaskPrerequisiteID, len(blockers)), RequireAcceptedAfter: accepted, DependenciesComplete: true,
	}
	for i, id := range after {
		p.After[i] = assistantwire.TaskID(id)
	}
	for i, id := range blockers {
		p.PrerequisiteBlockers[i] = assistantwire.TaskPrerequisiteID(id)
	}
	return p
}

func PlanningAgent(machine, session, title, cwd string, linked time.Time, released, dismissed *time.Time, startError string) assistantwire.TaskPlanningAgent {
	return assistantwire.TaskPlanningAgent{
		MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), Title: title, Cwd: cwd,
		LinkedAt: linked, ReleasedAt: utcPtr(released), DismissedAt: utcPtr(dismissed), StartError: assistantwire.TaskStartError(startError),
	}
}

func PlanningLink(todo, continues, supersededBy string) assistantwire.TaskPlanningLink {
	return assistantwire.TaskPlanningLink{
		TodoID: assistantwire.TaskID(todo), Continues: assistantwire.TaskID(continues), SupersededBy: assistantwire.TaskID(supersededBy),
	}
}

// SetPlanningMetadata attaches execution metadata and optional thread coordinates to p.
func SetPlanningMetadata(p *assistantwire.TaskPlanning, complete bool, startError, stage, stageKind, prURL, dueDate, threadChannel, threadChatID string) {
	p.DependenciesComplete = complete
	p.StartError, p.Stage, p.StageKind = assistantwire.TaskStartError(startError), stage, assistantwire.TaskStageKind(stageKind)
	p.PrURL, p.DueDate = prURL, dueDate
	if threadChannel != "" || threadChatID != "" {
		p.Thread = &assistantwire.TaskPlanningThread{Channel: threadChannel, ChatID: assistantwire.TaskChatID(threadChatID)}
	}
}

// Limit dependencies against the entire authorized list before conversation,
// phase, search and page selection. The final Names pass also covers free text.
func visiblePlanning(p *assistantwire.TaskPlanning, shown map[assistantwire.TaskID]bool) *assistantwire.TaskPlanning {
	out := *p
	out.After = slices.DeleteFunc(slices.Clone(p.After), func(id assistantwire.TaskID) bool { return !shown[id] })
	out.DependenciesComplete = p.DependenciesComplete && len(out.After) == len(p.After)
	out.PrerequisiteBlockers = slices.Clone(p.PrerequisiteBlockers)
	for i, id := range out.PrerequisiteBlockers {
		if !shown[assistantwire.TaskID(id)] {
			out.PrerequisiteBlockers[i] = ""
			out.DependenciesComplete = false
		}
	}
	out.Lineage = nil
	for _, step := range p.Lineage {
		if !shown[step.TodoID] {
			continue
		}
		if !shown[step.Continues] {
			step.Continues = ""
		}
		if !shown[step.SupersededBy] {
			step.SupersededBy = ""
		}
		out.Lineage = append(out.Lineage, step)
	}
	return &out
}
