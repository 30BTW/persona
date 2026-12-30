package strength

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

// WriteCapability maps every persistent or editor-mutating action to the
// private strength capability. Navigation, opening records and changing report
// ranges are read-only.
func (s *Strength) WriteCapability(action string) (healthapi.Capability, bool) {
	if isWriteAction(action) {
		return healthapi.CapabilityStrengthWrite, true
	}
	return "", false
}

func isWriteAction(action string) bool {
	switch action {
	case "exercise.create", "exercise.update", "exercise.archive", "exercise.restore", "exercise.delete", "catalog.link",
		"draft.new", "draft.repeat", "draft.add_set", "draft.remove_set", "draft.save",
		"draft.settle", "draft.discard", "draft.warmup",
		"compat.set", "compat.add", "compat.remove", "compat.save",
		// Legacy card/action ids accepted when a host forwards them as page
		// actions. HandleCardAction is the normal card entry point.
		"save", "discard":
		return true
	default:
		return false
	}
}

func permissionError(lang string) *ext.Error {
	return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: tr(lang, "toast.permission")}
}

func invalidError(lang string) *ext.Error {
	return &ext.Error{Code: "invalid_params", Message: tr(lang, "toast.invalid")}
}

// Action executes one page action. The write gate is checked here again, not
// only in the root, so direct feature callers fail closed under NoAccess.
func (s *Strength) Action(ctx context.Context, req healthapi.PageRequest) (*wire.ActionResult, error) {
	ui := req.UIRequest
	if ui == nil {
		ui = &ext.UIRequest{}
		req.UIRequest = ui
	}
	state, err := parsePageState(ui.State)
	if err != nil {
		return nil, err
	}
	lang := s.language(req.Locale)
	if state.Op == "" {
		state.Op = string(newCommandID())
	}
	if isWriteAction(ui.Action) && !req.Can(healthapi.CapabilityStrengthWrite) {
		return nil, permissionError(lang)
	}
	if isWriteAction(ui.Action) && s.store == nil {
		return nil, s.actionError(lang, ErrUnavailable)
	}
	values := ui.Values
	if values == nil {
		values = map[string]string{}
	}
	toast := ""
	pop := false

	switch ui.Action {
	case "":
		// Rendered below through the same checked path.
	case "strength.back", "back":
		applyBack(&state)
	case "exercises", "exercises.archived":
		state.Page, state.Archived = "strength.exercises", ui.Action == "exercises.archived"
		state.ExercisesOffset = 0
	case "exercises.page":
		if state.Page != "strength.exercises" {
			return nil, invalidError(lang)
		}
		state.ExercisesOffset = 0
		if raw := values["offset"]; raw != "" {
			offset, err := strconv.Atoi(raw)
			if err != nil || offset < 0 {
				return nil, invalidError(lang)
			}
			state.ExercisesOffset = offset
		}
	case "exercise.open":
		id := values["id"]
		if !validRecordID(id, 128) {
			return nil, invalidError(lang)
		}
		state.Page, state.Exercise = "strength.exercise", id
		state.HistoryOffset = 0
	case "history.page":
		offset, err := strconv.Atoi(values["offset"])
		if err != nil || offset < 0 {
			return nil, invalidError(lang)
		}
		switch state.Page {
		case "strength.exercise":
			state.HistoryOffset = offset
		case "strength.workouts":
			state.WorkoutsOffset = offset
		default:
			return nil, invalidError(lang)
		}
	case "history.compare":
		if (state.Page != "strength.workout" && state.Page != "strength.draft") || !validRecordID(values["id"], 128) {
			return nil, invalidError(lang)
		}
		state.Compare = values["id"]
	case "workouts":
		state.WorkoutsOffset = 0
		state.Page = "strength.workouts"
	case "workout.open":
		id := values["id"]
		if !validRecordID(id, 128) {
			return nil, invalidError(lang)
		}
		state.Page, state.Workout = "strength.workout", id
		state.Compare = ""
	case "plans":
		state.Page = "strength.plans"
	case "report":
		state.Page, state.Workout = "strength.report", ""
	case "report.workout":
		id := values["id"]
		if !validRecordID(id, 128) {
			return nil, invalidError(lang)
		}
		state.Page, state.Workout = "strength.report", id
	case "report.range":
		days, err := strconv.Atoi(values["days"])
		if err != nil || (days != 30 && days != 90 && days != 365) {
			return nil, invalidError(lang)
		}
		state.Days = days
		state.Page = "strength.report"
	case "draft.open", "compat.draft_open":
		if ui.Action == "compat.draft_open" {
			state.LegacyEditor = true
			state.Work = nil
		}
		id := values["id"]
		if !validRecordID(id, 128) {
			return nil, invalidError(lang)
		}
		if state.Draft != id {
			// A different draft must never reuse the previous draft's command
			// idempotency key. Retrying this same open action is harmless because
			// it only rotates again before rendering.
			state.Op = string(newCommandID())
		}
		state.Page, state.Draft, state.Revision = "strength.draft", id, 0
		state.Compare = ""
	case "draft.new", "draft.repeat":
		var draft Draft
		if ui.Action == "draft.repeat" {
			draft, err = s.repeatDraft(ctx, state, values["id"])
		} else {
			kind := DraftKind(values["kind"])
			if kind == "" {
				kind = DraftWorkout
			}
			draft, err = s.CreateDraft(ctx, kind, nil)
		}
		if err != nil {
			return nil, s.actionError(lang, err)
		}
		state = pageState{Page: "strength.draft", Draft: string(draft.ID), Revision: draft.Revision, Op: string(newCommandID()), Days: 30}
	case "exercise.create":
		exercise, err := s.CreateExercise(ctx, ExerciseInput{Name: values["new_exercise"]})
		if err != nil {
			return nil, s.actionError(lang, err)
		}
		state.Page, state.Exercise = "strength.exercise", string(exercise.ID)
		toast = tr(lang, "toast.saved")
	case "exercise.update":
		id := values["id"]
		if id == "" {
			id = state.Exercise
		}
		current, err := s.store.Exercise(ctx, ExerciseID(id))
		if err != nil {
			return nil, s.actionError(lang, err)
		}
		if current == nil {
			return nil, invalidError(lang)
		}
		// The page form edits the name only. Carry the other fields from the
		// row the CAS loop reads inside UpdateExercise, not from this pre-read
		// snapshot, so a concurrent tool partial update cannot be overwritten
		// when the store retries against the latest revision.
		updated, err := s.UpdateExercise(ctx, current.ID, func(fresh Exercise) ExerciseInput {
			return ExerciseInput{
				Name: values["name"], Aliases: fresh.Aliases,
				PrimaryMuscles: fresh.PrimaryMuscles, SecondaryMuscles: fresh.SecondaryMuscles,
				Equipment: fresh.Equipment, WeightRule: fresh.WeightRule, Setting: fresh.Setting,
			}
		})
		if err != nil {
			return nil, s.actionError(lang, err)
		}
		state.Page, state.Exercise = "strength.exercise", string(updated.ID)
		toast = tr(lang, "toast.saved")
	case "exercise.archive", "exercise.restore":
		id := state.Exercise
		if state.Page == "strength.exercises" {
			id = values["id"]
		} else if state.Page != "strength.exercise" || (values["id"] != "" && values["id"] != id) {
			return nil, invalidError(lang)
		}
		if !validRecordID(id, 128) {
			return nil, invalidError(lang)
		}
		archive := ui.Action == "exercise.archive"
		if err := s.store.SetExerciseArchived(ctx, ExerciseID(id), archive, s.clock.Now()); err != nil {
			return nil, s.actionError(lang, err)
		}
		toast = tr(lang, "toast.archived")
		if !archive {
			toast = tr(lang, "toast.restored")
			state.Archived, state.ExercisesOffset = false, 0
		}
	case "exercise.delete":
		id := values["id"]
		if id == "" {
			id = state.Exercise
		}
		if _, err := s.DeleteExercise(ctx, ExerciseID(id)); err != nil {
			return nil, s.actionError(lang, err)
		}
		state.Page, state.Exercise = "strength.exercises", ""
		toast = tr(lang, "toast.deleted")
	case "catalog.link":
		id := values["id"]
		if id == "" {
			id = state.Exercise
		}
		expected := CatalogKey(values["expected"])
		next := CatalogKey(strings.TrimSpace(values["key"]))
		changed, err := s.LinkCatalog(ctx, ExerciseID(id), expected, next)
		if err != nil {
			return nil, s.actionError(lang, err)
		}
		state.Page, state.Exercise = "strength.exercise", id
		if changed {
			toast = tr(lang, "toast.saved")
		} else {
			toast = tr(lang, "toast.link_conflict")
		}
	case "draft.warmup":
		if raw, ok := values["warmup"]; ok && (raw == "true" || raw == "false") {
			state.Warmup = raw == "true"
		} else {
			state.Warmup = !state.Warmup
		}
	case "compat.set", "compat.add", "compat.remove", "compat.save":
		if !state.LegacyEditor {
			return nil, invalidError(lang)
		}
		action := strings.TrimPrefix(ui.Action, "compat.")
		toast, pop, err = s.compatEditorAction(ctx, &state, values, action, lang)
		if err != nil {
			return nil, err
		}
	case "draft.add_set":
		toast, err = s.addActionSet(ctx, &state, values, lang)
		if err != nil {
			return nil, err
		}
	case "draft.remove_set":
		toast, err = s.removeActionSet(ctx, &state, values, lang)
		if err != nil {
			return nil, err
		}
	case "draft.save":
		toast, err = s.saveActionDraft(ctx, &state, lang)
		if err != nil {
			return nil, err
		}
	case "draft.settle", "save":
		toast, err = s.settleActionDraft(ctx, &state, SettleSave, lang)
		if err != nil {
			return nil, err
		}
	case "draft.discard", "discard":
		toast, err = s.settleActionDraft(ctx, &state, SettleDiscard, lang)
		if err != nil {
			return nil, err
		}
	default:
		return nil, invalidError(lang)
	}

	view, err := s.renderView(ctx, state, lang, req.Can(healthapi.CapabilityStrengthWrite))
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: view, Toast: toast, Pop: pop}, nil
}

func applyBack(state *pageState) {
	switch state.Page {
	case "strength.exercise":
		state.Page, state.Exercise = "strength.exercises", ""
	case "strength.workout":
		state.Page, state.Workout = "strength.workouts", ""
	case "strength.report":
		if state.Workout != "" {
			state.Page = "strength.workout"
		} else {
			state.Page = "strength"
		}
	case "strength.draft":
		state.Page, state.Draft, state.Revision = "strength", "", 0
	default:
		state.Page = "strength"
		state.Exercise, state.Workout, state.Draft = "", "", ""
	}
}

func (s *Strength) addActionSet(ctx context.Context, state *pageState, values map[string]string, lang string) (string, error) {
	draft, err := s.requireDraft(ctx, state)
	if err != nil {
		return "", s.actionError(lang, err)
	}
	row, err := parseDraftSet(values, state.Warmup)
	if err != nil {
		return "", invalidError(lang)
	}
	body := cloneDraft(*draft).Body
	body.Sets = append(body.Sets, row)
	if len(body.Sets) > maxDraftSets {
		return "", invalidError(lang)
	}
	saved, err := s.SaveDraft(ctx, draft.ID, expectedRevision(state, draft), body)
	if err != nil {
		return s.draftSaveError(ctx, state, lang, err)
	}
	state.Revision = saved.Revision
	state.Warmup = false
	return tr(lang, "toast.saved"), nil
}

func (s *Strength) removeActionSet(ctx context.Context, state *pageState, values map[string]string, lang string) (string, error) {
	draft, err := s.requireDraft(ctx, state)
	if err != nil {
		return "", s.actionError(lang, err)
	}
	index, err := strconv.Atoi(values["index"])
	if err != nil || index < 0 || index >= len(draft.Body.Sets) {
		return "", invalidError(lang)
	}
	saved, err := s.RemoveDraftSet(ctx, draft.ID, expectedRevision(state, draft), index)
	if err != nil {
		return s.draftSaveError(ctx, state, lang, err)
	}
	state.Revision = saved.Revision
	return tr(lang, "toast.saved"), nil
}

func (s *Strength) saveActionDraft(ctx context.Context, state *pageState, lang string) (string, error) {
	draft, err := s.requireDraft(ctx, state)
	if err != nil {
		return "", s.actionError(lang, err)
	}
	saved, err := s.SaveDraft(ctx, draft.ID, expectedRevision(state, draft), cloneDraft(*draft).Body)
	if err != nil {
		return s.draftSaveError(ctx, state, lang, err)
	}
	state.Revision = saved.Revision
	return tr(lang, "toast.saved"), nil
}

func (s *Strength) settleActionDraft(ctx context.Context, state *pageState, action SettlementAction, lang string) (string, error) {
	draft, err := s.requireDraft(ctx, state)
	if err != nil {
		return "", s.actionError(lang, err)
	}
	result, err := s.Settle(ctx, SettlementCommand{
		DraftID: draft.ID, CardID: draft.Card.ID, CommandID: CommandID(state.Op),
		Action: action, ExpectedRevision: expectedRevision(state, draft),
		ExpectedCardVersion: draft.Card.Version, Lang: lang,
	})
	if err != nil {
		return "", s.actionError(lang, err)
	}
	if result.Draft != nil {
		state.Revision = result.Draft.Revision
	}
	toast := ""
	rotateCommand := false
	switch result.Outcome {
	case SettlementApplied, SettlementReplayed:
		rotateCommand = true
		if action == SettleDiscard {
			toast = tr(lang, "toast.discarded")
		} else {
			toast = tr(lang, "toast.settled")
		}
	case SettlementCommandConflict, SettlementAlreadySettled:
		rotateCommand = true
		toast = tr(lang, "toast.already_settled")
	case SettlementVersionMismatch:
		toast = tr(lang, "toast.changed")
		if result.Draft != nil && result.Draft.Status.Settled() {
			rotateCommand = true
		}
	case SettlementNotFound:
		toast = tr(lang, "toast.not_found")
	default:
		toast = tr(lang, "toast.unavailable")
	}
	if rotateCommand {
		// The old command now has a terminal receipt. A later action on this
		// settled page or the next draft must start a new idempotency identity.
		state.Op = string(newCommandID())
	}
	return toast, nil
}

func (s *Strength) requireDraft(ctx context.Context, state *pageState) (*Draft, error) {
	if state.Draft == "" {
		return nil, ErrInvalidDraft
	}
	draft, err := s.store.Draft(ctx, DraftID(state.Draft))
	if err != nil {
		return nil, err
	}
	if draft == nil {
		return nil, ErrDraftNotFound
	}
	return draft, nil
}

func expectedRevision(state *pageState, draft *Draft) int64 {
	if state.Revision > 0 {
		return state.Revision
	}
	return draft.Revision
}

func (s *Strength) draftSaveError(ctx context.Context, state *pageState, lang string, err error) (string, error) {
	var conflict *DraftConflictError
	if errors.As(err, &conflict) {
		state.Revision = conflict.Current.Revision
		return tr(lang, "toast.changed"), nil
	}
	if errors.Is(err, ErrInvalidSet) || errors.Is(err, ErrInvalidPlan) || errors.Is(err, ErrInvalidDraft) {
		return "", invalidError(lang)
	}
	return "", s.actionError(lang, err)
}

func parseDraftSet(values map[string]string, fallbackWarmup bool) (DraftSet, error) {
	exercise := ExerciseID(strings.TrimSpace(values["exercise"]))
	weight, err := strconv.ParseFloat(strings.TrimSpace(values["weight"]), 64)
	if err != nil {
		return DraftSet{}, ErrInvalidSet
	}
	reps, err := strconv.Atoi(strings.TrimSpace(values["reps"]))
	if err != nil {
		return DraftSet{}, ErrInvalidSet
	}
	warmup := fallbackWarmup
	if raw := values["warmup"]; raw == "true" {
		warmup = true
	} else if raw == "false" {
		warmup = false
	}
	row := DraftSet{ExerciseID: exercise, WeightKg: weight, Reps: reps, Warmup: warmup}
	if !validRecordID(string(exercise), 128) || !validWeight(weight) || reps < 1 || reps > 1000 {
		return DraftSet{}, ErrInvalidSet
	}
	return row, nil
}

func (s *Strength) actionError(lang string, err error) *ext.Error {
	switch {
	case errors.Is(err, ErrPermission):
		return permissionError(lang)
	case errors.Is(err, ErrExerciseNameExists):
		return &ext.Error{Code: "invalid_params", Message: tr(lang, "toast.name_exists")}
	case errors.Is(err, ErrInvalidExercise), errors.Is(err, ErrInvalidSet),
		errors.Is(err, ErrInvalidPlan), errors.Is(err, ErrInvalidDraft), errors.Is(err, ErrInvalidCommand):
		return invalidError(lang)
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrDraftNotFound):
		return &ext.Error{Code: "not_found", Message: tr(lang, "toast.not_found")}
	default:
		return &ext.Error{Code: "unavailable", Message: tr(lang, "toast.unavailable")}
	}
}
