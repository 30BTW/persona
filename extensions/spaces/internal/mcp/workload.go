package mcp

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/project"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const prerequisitePreview = 12

var errWorkloadPage = errors.New("Request a new workload forecast for the same goals and calendar before continuing.")

func workloadInput() map[string]any {
	fields := projectCalendar("Total minutes available across all selected goals per workday. Default 240. Include the full effort of ongoing tasks.")
	fields["goal_ids"] = map[string]any{"type": "array", "minItems": 2, "maxItems": project.MaxWorkloadGoals, "uniqueItems": true,
		"items": str("Exact open goal record ID."), "description": "Two to eight open goals from the same project space."}
	fields["offset"] = offset()
	fields["revision"] = str("Copy from project_workload with the same goals and calendar when continuing a section.")
	fields["section"] = map[string]any{"type": "string", "enum": []string{"deadlines", "tasks", "days", "ready", "late", "review", "chain", "dependencies"},
		"description": "Cumulative deadline demand (default), ordered work, daily allocation, ready tasks, late tasks, unscheduled tasks, longest chain or open dependency links."}
	return object(fields, "goal_ids")
}

type workloadRequest struct {
	project.Options
	Goals    []string `json:"goal_ids"`
	Revision string   `json:"revision"`
	Section  string   `json:"section"`
	Offset   int      `json:"offset"`
}

type workLink struct {
	Goal      string `json:"goal_id"`
	Task      string `json:"task_id"`
	NeedsGoal string `json:"prerequisite_goal_id"`
	Needs     string `json:"prerequisite_task_id"`
	Across    bool   `json:"cross_goal"`
}

type workloadPage struct {
	project.Workload
	Section string     `json:"section"`
	Matches int        `json:"matches"`
	Next    int        `json:"next_offset,omitempty"`
	Links   []workLink `json:"dependencies,omitempty"`
}

// Keep both nested lists small even for one highly connected record.
// The separate dependency section pages all open links in task order.
func previewTask(task project.WorkTask) project.WorkTask {
	if len(task.WaitingFor) > prerequisitePreview {
		task.WaitingFor = task.WaitingFor[:prerequisitePreview]
		task.Clipped = true
	}
	if len(task.Across) > prerequisitePreview {
		task.Across = task.Across[:prerequisitePreview]
		task.Clipped = true
	}
	return task
}

func (out *workloadPage) pageLinks(tasks []project.WorkTask, offset int) {
	owners := make(map[string]string, len(tasks))
	for _, t := range tasks {
		owners[t.ID] = t.GoalID
	}
	for _, t := range tasks {
		for _, id := range t.WaitingFor {
			if out.Matches >= offset && len(out.Links) < projectPageSize {
				out.Links = append(out.Links, workLink{Goal: t.GoalID, Task: t.ID, NeedsGoal: owners[id], Needs: id, Across: t.GoalID != owners[id]})
			}
			out.Matches++
		}
	}
}

func runWorkload(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a workloadRequest
	if !readToolArgs(raw, workloadInput(), &a) {
		return nil, project.ErrWorkload
	}
	if a.Section == "" {
		a.Section = "deadlines"
	}
	if a.Offset%projectPageSize != 0 || a.Offset > 0 && a.Revision == "" {
		return nil, errWorkloadPage
	}
	report, err := project.PlanWorkload(b, a.Goals, now, a.Options)
	if err != nil {
		return nil, err
	}
	if a.Revision != "" && a.Revision != report.Revision {
		return nil, errWorkloadPage
	}
	out := workloadPage{Workload: report, Section: a.Section}
	out.Tasks, out.Days, out.Deadlines = nil, nil, nil
	switch a.Section {
	case "deadlines":
		out.Matches = len(report.Deadlines)
	case "days":
		out.Matches = len(report.Days)
	case "dependencies":
		out.pageLinks(report.Tasks, a.Offset)
	default:
		match, err := projectFilter(a.Section)
		if err != nil || match == nil {
			return nil, errProjectPage
		}
		for _, task := range report.Tasks {
			if !match(task.Task) {
				continue
			}
			if out.Matches >= a.Offset && len(out.Tasks) < projectPageSize {
				out.Tasks = append(out.Tasks, previewTask(task))
			}
			out.Matches++
		}
	}
	if a.Offset > 0 && a.Offset >= out.Matches {
		return nil, errWorkloadPage
	}
	end := min(a.Offset+projectPageSize, out.Matches)
	if end < out.Matches {
		out.Next = end
	}
	if a.Section == "deadlines" {
		out.Deadlines = report.Deadlines[a.Offset:end]
	}
	if a.Section == "days" {
		out.Days = report.Days[a.Offset:end]
	}
	return out, nil
}
