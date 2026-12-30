package main

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

var compatModernDraftIDPattern = regexp.MustCompile(`^draft-[A-Za-z0-9._:-]{1,96}$`)

// compatValidateStrengthUIState keeps the legacy page-state bounds for the
// older strength UI. Newer page names are left to the strength feature's own
// parser when a newer client sends them to the same endpoint.
func compatValidateStrengthUIState(raw string) error {
	if len(raw) > healthapi.MaxStateBytes {
		return healthapi.ErrInvalidState
	}
	var state struct {
		Page            string            `json:"page"`
		Exercise        string            `json:"exercise"`
		Draft           string            `json:"draft"`
		Metric          string            `json:"metric"`
		Days            int               `json:"days"`
		Offset          int               `json:"offset"`
		ExercisesOffset int               `json:"exercises_offset"`
		DraftsOffset    int               `json:"drafts_offset"`
		MusclesOffset   int               `json:"muscles_offset"`
		Rev             int64             `json:"rev"`
		Work            []json.RawMessage `json:"work"`
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return healthapi.ErrInvalidState
		}
	}
	switch state.Page {
	case "strength", "strength.exercises", "strength.workouts", "strength.workout", "strength.plans",
		"strength.report", "strength.draft":
		return nil
	case "strength.overview", "strength.exercise", "strength.edit", "strength.home":
	default:
		return healthapi.ErrInvalidState
	}
	if state.Days == 0 {
		state.Days = 30
	}
	if state.Metric == "" {
		state.Metric = "weight"
	}
	if (state.Days != 30 && state.Days != 90 && state.Days != 365) ||
		(state.Metric != "weight" && state.Metric != "e1rm") ||
		state.Offset < 0 || state.ExercisesOffset < 0 || state.DraftsOffset < 0 || state.MusclesOffset < 0 ||
		len(state.Work) > 40 {
		return healthapi.ErrInvalidState
	}
	if state.Page == "strength.exercise" && !strength.ValidEditorExerciseID(state.Exercise) {
		return healthapi.ErrInvalidState
	}
	if state.Page == "strength.edit" && (state.Rev < 0 ||
		(!compatUUIDPattern.MatchString(state.Draft) && !compatModernDraftIDPattern.MatchString(state.Draft))) {
		return healthapi.ErrInvalidState
	}
	return nil
}

func compatSetStrengthState(raw string, fields map[string]any) string {
	var state map[string]any
	if json.Unmarshal([]byte(raw), &state) != nil || state == nil {
		return raw
	}
	for key, value := range fields {
		state[key] = value
	}
	encoded, err := json.Marshal(state)
	if err != nil || len(encoded) > healthapi.MaxStateBytes {
		return raw
	}
	return string(encoded)
}

// compatAdaptStrengthUIAction maps the read/navigation half of the old
// strength page vocabulary. The old draft editor's whole-working-copy
// set/add/remove/save actions are intentionally not translated to modern
// immediate draft mutations; those remain unsupported rather than risking a
// wrong write. It returns true when the old cancel action should pop after a
// successful render.
func compatAdaptStrengthUIAction(req *wire.UIRequest) bool {
	action, id, _ := strings.Cut(req.Action, ":")
	if id != "" {
		if req.Values == nil {
			req.Values = map[string]string{}
		}
		if req.Values["id"] == "" {
			req.Values["id"] = id
		}
	}
	switch action {
	case "draft":
		req.Action = "compat.draft_open"
	case "set", "remove":
		req.Action = "compat." + action
		if req.Values == nil {
			req.Values = map[string]string{}
		}
		if id != "" {
			req.Values["index"] = id
		}
	case "add":
		req.Action = "compat.add"
	case "save":
		if compatLegacyEditorState(req.State) {
			req.Action = "compat.save"
		}
	case "cancel":
		req.Action = ""
		return true
	case "overview":
		req.State = compatSetStrengthState(req.State, map[string]any{"page": "strength.overview"})
		req.Action = ""
	case "exercise":
		req.Action = "exercise.open"
	case "delete":
		req.Action = "exercise.delete"
	case "manage", "done", "more_exercises", "first_exercises", "more_drafts", "first_drafts",
		"more_muscles", "first_muscles", "older", "latest", "metric",
		"rename", "setting", "rule", "update", "undo",
		"catalog_edit", "catalog_cancel", "catalog_save", "catalog_unlink",
		"offline_install", "offline_cancel", "offline_remove", "offline_overview",
		"offline_steps_show", "offline_steps_hide":
		// These legacy management, pagination, catalog and offline controls have
		// no exact modern action. Fail retryably instead of acknowledging a no-op.
		req.Action = "compat.unsupported"
	case "range":
		if days, err := strconv.Atoi(req.Values["days"]); err == nil && (days == 30 || days == 90 || days == 365) {
			req.State = compatSetStrengthState(req.State, map[string]any{"days": days})
		}
		req.Action = ""
	}
	return false
}

func compatLegacyEditorState(raw string) bool {
	var state struct {
		Page string `json:"page"`
	}
	return json.Unmarshal([]byte(raw), &state) == nil && state.Page == "strength.edit"
}
