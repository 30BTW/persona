package strength

import (
	"context"
	"errors"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

var legacyExerciseUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var modernExerciseID = regexp.MustCompile(`^ex-[A-Za-z0-9._:-]{1,96}$`)

// legacyWorkSet is the old strength.edit working-copy row. Unlike DraftSet it
// keeps Weight nullable so malformed submitted state is rejected rather than
// silently becoming zero.
type legacyWorkSet struct {
	Exercise string     `json:"exercise"`
	Weight   *float64   `json:"weight"`
	Reps     int        `json:"reps"`
	Warmup   bool       `json:"warmup,omitempty"`
	At       *time.Time `json:"at,omitempty"`
}

func legacyWorkFromDraft(sets []DraftSet) []legacyWorkSet {
	work := make([]legacyWorkSet, 0, len(sets))
	for _, set := range sets {
		weight := set.WeightKg
		row := legacyWorkSet{Exercise: string(set.ExerciseID), Weight: &weight, Reps: set.Reps, Warmup: set.Warmup}
		if set.At != nil {
			at := *set.At
			row.At = &at
		}
		work = append(work, row)
	}
	return work
}

func (s *Strength) compatEditorAction(
	ctx context.Context, state *pageState, values map[string]string, action, lang string,
) (string, bool, error) {
	draft, err := s.requireDraft(ctx, state)
	if err != nil {
		return "", false, s.actionError(lang, err)
	}
	previousRevision := state.Revision
	if state.Work == nil || previousRevision != draft.Revision {
		state.Work = legacyWorkFromDraft(draft.Body.Sets)
		state.Revision = draft.Revision
	}
	if previousRevision > 0 && previousRevision != draft.Revision {
		state.Work = nil
		return tr(lang, "toast.changed"), false, nil
	}
	if draft.Status != DraftOpen {
		state.Work = nil
		return tr(lang, "draft.status_"+string(draft.Status)), false, nil
	}

	previousExercises := make([]string, len(state.Work))
	for i := range state.Work {
		previousExercises[i] = strings.ToLower(state.Work[i].Exercise)
	}
	if err := applyLegacyWorkValues(state.Work, values); err != nil {
		return "", false, invalidError(lang)
	}
	if !validLegacyWorkValues(state.Work, s.clock.Now()) {
		return "", false, invalidError(lang)
	}
	exercises, err := s.exerciseMap(ctx)
	if err != nil {
		return "", false, s.actionError(lang, err)
	}
	for i := range state.Work {
		if strings.ToLower(state.Work[i].Exercise) == previousExercises[i] {
			continue
		}
		if !validLegacyExercise(exercises, state.Work[i].Exercise) {
			return "", false, invalidError(lang)
		}
	}

	switch action {
	case "set":
		return "", false, nil
	case "add":
		if len(state.Work) == 0 || len(state.Work) >= 40 {
			return "", false, invalidError(lang)
		}
		last := state.Work[len(state.Work)-1]
		if !validLegacyExercise(exercises, last.Exercise) {
			return "", false, invalidError(lang)
		}
		if last.Weight != nil {
			weight := *last.Weight
			last.Weight = &weight
		}
		if last.At != nil {
			at := *last.At
			last.At = &at
		}
		state.Work = append(state.Work, last)
		return "", false, nil
	case "remove":
		index, err := strconv.Atoi(values["index"])
		if err != nil || index < 0 || index >= len(state.Work) || len(state.Work) < 2 {
			return "", false, invalidError(lang)
		}
		state.Work = append(state.Work[:index], state.Work[index+1:]...)
		return "", false, nil
	case "save":
		for _, row := range state.Work {
			if !validLegacyExercise(exercises, row.Exercise) {
				return "", false, invalidError(lang)
			}
		}
		body, err := compatLegacyDraftBody(draft.Body, state.Work)
		if err != nil {
			return "", false, invalidError(lang)
		}
		saved, err := s.SaveDraft(ctx, draft.ID, state.Revision, body)
		if err != nil {
			var conflict *DraftConflictError
			if errors.As(err, &conflict) {
				state.Work = nil
			}
			toast, saveErr := s.draftSaveError(ctx, state, lang, err)
			return toast, false, saveErr
		}
		state.Revision = saved.Revision
		state.Work = legacyWorkFromDraft(saved.Body.Sets)
		return tr(lang, "toast.saved"), true, nil
	default:
		return "", false, invalidError(lang)
	}
}

func applyLegacyWorkValues(work []legacyWorkSet, values map[string]string) error {
	for i := range work {
		row := &work[i]
		suffix := "_" + strconv.Itoa(i)
		if value, ok := values["exercise"+suffix]; ok {
			row.Exercise = strings.ToLower(value)
		}
		if value, ok := values["weight"+suffix]; ok {
			weight, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return err
			}
			row.Weight = &weight
		}
		if value, ok := values["reps"+suffix]; ok {
			reps, err := strconv.Atoi(value)
			if err != nil {
				return err
			}
			row.Reps = reps
		}
		if value, ok := values["warmup"+suffix]; ok {
			if value != "true" && value != "false" {
				return errors.New("invalid warmup value")
			}
			row.Warmup = value == "true"
		}
	}
	return nil
}

func validLegacyWorkValues(work []legacyWorkSet, now time.Time) bool {
	if len(work) < 1 || len(work) > 40 {
		return false
	}
	earliest := time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
	latest := now.UTC().Add(24 * time.Hour)
	for _, row := range work {
		if !validLegacyExerciseID(row.Exercise) || row.Weight == nil || row.Reps < 1 || row.Reps > 1000 {
			return false
		}
		weight := *row.Weight
		if math.IsNaN(weight) || math.IsInf(weight, 0) || weight < 0 || weight > 1000 ||
			math.Abs(weight*100-math.Round(weight*100)) > 1e-8 {
			return false
		}
		if row.At != nil && (row.At.IsZero() || row.At.Before(earliest) || row.At.After(latest)) {
			return false
		}
	}
	return true
}

func validLegacyExerciseID(id string) bool {
	return legacyExerciseUUID.MatchString(id) || modernExerciseID.MatchString(id)
}

func validLegacyExercise(exercises map[ExerciseID]Exercise, id string) bool {
	exercise, ok := exercises[ExerciseID(strings.ToLower(id))]
	return ok && exercise.DeletedAt == nil && exercise.WeightRule != ""
}

func compatLegacyDraftBody(current DraftBody, work []legacyWorkSet) (DraftBody, error) {
	body := current
	body.Sets = make([]DraftSet, len(work))
	for i, row := range work {
		if row.Weight == nil {
			return DraftBody{}, ErrInvalidDraft
		}
		var set DraftSet
		if i < len(current.Sets) {
			set = current.Sets[i]
		}
		set.ExerciseID = ExerciseID(strings.ToLower(row.Exercise))
		set.WeightKg = *row.Weight
		if i >= len(current.Sets) || current.Sets[i].WeightKg != *row.Weight {
			set.WeightHundredths = nil
		}
		set.Reps = row.Reps
		set.Warmup = row.Warmup
		if row.At != nil {
			at := *row.At
			set.At = &at
		} else {
			set.At = nil
		}
		body.Sets[i] = set
	}
	return body, nil
}

func (s *Strength) legacyDraftSections(
	state *pageState, draft *Draft, exercises map[ExerciseID]Exercise, lang string, canWrite bool,
) (string, []wire.Section) {
	status := tr(lang, "draft.status_open")
	if draft.Status != DraftOpen {
		status = tr(lang, "draft.status_"+string(draft.Status))
	}
	sections := []wire.Section{{Key: "draft-status", Items: []wire.Component{
		{Type: "row", Key: "draft-status-row", Title: status, Value: formatTime(draft.UpdatedAt, s.location)},
	}}}
	if draft.Status != DraftOpen || !canWrite {
		return tr(lang, "draft.title"), sections
	}

	active := make([]Exercise, 0, len(exercises))
	for _, exercise := range exercises {
		if exercise.DeletedAt == nil {
			active = append(active, exercise)
		}
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].Name != active[j].Name {
			return active[i].Name < active[j].Name
		}
		return active[i].ID < active[j].ID
	})
	choices := make([]wire.Choice, 0, len(active))
	for _, exercise := range active {
		choices = append(choices, wire.Choice{Value: string(exercise.ID), Title: exercise.Name})
	}

	weightStep, repsStep := 2.5, 1.0
	zero, weightMax, repsMax := 0.0, 1000.0, 1000.0
	for i, row := range state.Work {
		index := strconv.Itoa(i)
		name := exercises[ExerciseID(row.Exercise)].Name
		if name == "" {
			name = tr(lang, "report.unknown_exercise")
		}
		weight := 0.0
		if row.Weight != nil {
			weight = *row.Weight
		}
		items := []wire.Component{
			{Type: "field", Key: "exercise_" + index, Kind: "choice", Label: tr(lang, "field.exercise"),
				Name: "exercise_" + index, Value: row.Exercise, Choices: choices},
			{Type: "row", Key: "weight_" + index, Title: tr(lang, "field.weight"), Control: &wire.RowControl{
				Kind: "stepper", Name: "weight_" + index, Value: &weight, Step: &weightStep,
				Min: &zero, Max: &weightMax, Action: wire.Action{ID: "set:" + index, Submit: true},
			}},
			{Type: "row", Key: "reps_" + index, Title: tr(lang, "field.reps"), Control: &wire.RowControl{
				Kind: "stepper", Name: "reps_" + index, Value: float64Pointer(float64(row.Reps)), Step: &repsStep,
				Min: &repsStep, Max: &repsMax, Action: wire.Action{ID: "set:" + index, Submit: true},
			}},
			{Type: "row", Key: "warmup_" + index, Title: tr(lang, "field.warmup"), Control: &wire.RowControl{
				Kind: "switch", Name: "warmup_" + index, On: row.Warmup,
				Action: wire.Action{ID: "set:" + index, Submit: true},
			}},
		}
		if len(state.Work) > 1 {
			items = append(items, wire.Component{Type: "button", Key: "remove_" + index,
				Title: tr(lang, "action.remove"), Action: &wire.Action{ID: "remove:" + index, Submit: true}})
		}
		sections = append(sections, wire.Section{Title: name, Items: items})
	}

	actions := []wire.Component{
		{Type: "button", Key: "compat-cancel", Title: tr(lang, "action.cancel"), Action: &wire.Action{ID: "cancel"}},
		{Type: "button", Key: "compat-save", Title: tr(lang, "action.save_draft"),
			Action: &wire.Action{ID: "save", Submit: true}},
	}
	if len(state.Work) < 40 {
		actions = append([]wire.Component{{Type: "button", Key: "compat-add",
			Title: tr(lang, "action.add_set"), Action: &wire.Action{ID: "add", Submit: true}}}, actions...)
	}
	sections = append(sections, wire.Section{Key: "draft-actions", Items: actions})
	return tr(lang, "draft.title"), sections
}

func float64Pointer(value float64) *float64 { return &value }
