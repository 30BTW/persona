package mcp

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/project"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const projectPageSize = 8

var errProjectPage = errors.New("Choose a project section and follow its next offset with the current revision.")

func projectCalendar(daily string) map[string]any {
	minutes := func(description string) map[string]any {
		return map[string]any{"type": "integer", "minimum": 1, "maximum": project.MaxMinutes, "description": description}
	}
	return map[string]any{
		"start":           str("Local YYYY-MM-DD, today or later. Defaults to today."),
		"daily_minutes":   minutes(daily),
		"compare_minutes": minutes("Optional different daily budget. Alternative totals only, never used to write dates."),
		"weekdays": map[string]any{"type": "array", "minItems": 1, "maxItems": 7, "uniqueItems": true,
			"items": map[string]any{"type": "integer", "minimum": 1, "maximum": 7}, "description": "Working days, Monday 1 to Sunday 7. Default Monday through Friday."},
		"days_off": map[string]any{"type": "array", "minItems": 1, "maxItems": project.MaxDaysOff, "uniqueItems": true,
			"items": str("Local YYYY-MM-DD."), "description": "Excluded dates in the 366-day window beginning on start."},
	}
}

func projectInput(save bool) map[string]any {
	fields := projectCalendar("Time for this goal per working day. Default 240. Count the full stated effort of ongoing tasks.")
	fields["goal_id"] = str("Exact open goal record ID from a project space.")
	fields["revision"] = str("Copy the revision from project_plan with the same goal and calendar. Required to save or continue.")
	if save {
		entry := object(map[string]any{"task_id": str("One task with can_fill_due true."), "due": str("Exact finish date from the selected budget.")}, "task_id", "due")
		fields["dates"] = map[string]any{"type": "array", "minItems": 1, "maxItems": project.MaxChoices, "items": entry,
			"description": "Only task IDs and dates the owner chose to fill. Existing deadlines cannot be replaced."}
		return object(fields, "goal_id", "revision", "dates")
	}
	fields["offset"] = offset()
	fields["section"] = map[string]any{"type": "string", "enum": []string{"tasks", "ready", "review", "chain", "late", "days"},
		"description": "Choose ordered tasks (default), available work, unscheduled tasks, the longest chain, missed deadlines or working days."}
	return object(fields, "goal_id")
}

type projectRequest struct {
	project.Options
	GoalID   string           `json:"goal_id"`
	Revision string           `json:"revision"`
	Section  string           `json:"section"`
	Offset   int              `json:"offset"`
	Dates    []project.Choice `json:"dates"`
}

type projectPage struct {
	project.Schedule
	Section string `json:"section"`
	Matches int    `json:"matches"`
	Next    int    `json:"next_offset,omitempty"`
}

func projectFilter(section string) (func(project.Task) bool, error) {
	switch section {
	case "tasks":
		return func(project.Task) bool { return true }, nil
	case "ready":
		return func(t project.Task) bool { return t.Ready }, nil
	case "review":
		return func(t project.Task) bool { return t.Issue != "" }, nil
	case "chain":
		return func(t project.Task) bool { return t.OnChain }, nil
	case "late":
		return func(t project.Task) bool { return t.Late }, nil
	case "days":
		return nil, nil
	default:
		return nil, errProjectPage
	}
}

func runProjectPlan(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a projectRequest
	if !readToolArgs(raw, projectInput(false), &a) {
		return nil, project.ErrCalendar
	}
	if a.Section == "" {
		a.Section = "tasks"
	}
	match, err := projectFilter(a.Section)
	if err != nil {
		return nil, err
	}
	s, err := project.Plan(b, a.GoalID, now, a.Options)
	if err != nil {
		return nil, err
	}
	if (a.Offset > 0 || a.Revision != "") && a.Revision != s.Revision {
		return nil, project.ErrStale
	}
	out := projectPage{Schedule: s, Section: a.Section}
	out.Tasks = nil
	out.Days = nil
	if a.Section == "days" {
		out.Matches = len(s.Days)
	} else {
		for _, row := range s.Tasks {
			if match(row) {
				out.Tasks = append(out.Tasks, row)
			}
		}
		out.Matches = len(out.Tasks)
	}
	if a.Offset > 0 && (a.Offset >= out.Matches || a.Offset%projectPageSize != 0) {
		return nil, errProjectPage
	}
	end := min(a.Offset+projectPageSize, out.Matches)
	if end < out.Matches {
		out.Next = end
	}
	if a.Section == "days" {
		out.Days = s.Days[a.Offset:end]
	} else {
		out.Tasks = out.Tasks[a.Offset:end]
	}
	return out, nil
}

func runProjectSave(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var a projectRequest
	if !readToolArgs(raw, projectInput(true), &a) {
		return nil, project.ErrSelection
	}
	return project.Apply(b, a.GoalID, now, a.Options, a.Revision, a.Dates)
}
