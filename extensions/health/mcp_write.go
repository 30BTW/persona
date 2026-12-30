package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

const (
	healthExerciseArchive      wire.MCPToolName = "health_exercise_archive"
	healthPlanUpdate           wire.MCPToolName = "health_plan_update"
	healthIntakeSettingsUpdate wire.MCPToolName = "health_intake_settings_update"
)

type healthWriteResult struct {
	text    string
	changed bool
}

type healthWriteRun struct {
	digest [sha256.Size]byte
	result wire.MCPToolCallResult
}

func (svc *service) doHealthWrite(ctx context.Context, params wire.MCPToolDoParams) (wire.MCPToolCallResult, error) {
	// The host sends the exact approved arguments in Args. Request IDs are
	// host-owned and valid only for this tool, conversation and payload.
	digest := sha256.Sum256([]byte(string(params.Contribution) + "\x00" + string(params.ConversationID) + "\x00" + string(params.Args)))
	svc.writeMu.Lock()
	defer svc.writeMu.Unlock()
	if prior, ok := svc.writeRuns[params.RequestID]; ok {
		if prior.digest != digest {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "conflict", Message: "This approval was already used for a different Health write."}
		}
		return prior.result, nil
	}
	if err := ctx.Err(); err != nil {
		return wire.MCPToolCallResult{}, healthWriteUnavailable(svc.language(nil))
	}
	written, err := svc.runHealthWrite(ctx, params.Contribution, params.Args, true)
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	result := wire.MCPToolCallResult{Text: written.text}
	if svc.writeRuns == nil {
		svc.writeRuns = make(map[wire.MCPToolRequestID]healthWriteRun)
	}
	svc.writeRuns[params.RequestID] = healthWriteRun{digest: digest, result: result}
	if written.changed {
		svc.invalidateHome()
	}
	return result, nil
}

func (svc *service) runHealthWrite(ctx context.Context, id wire.MCPToolName, args wire.MCPToolArguments, apply bool) (healthWriteResult, error) {
	lang := svc.language(nil)
	switch id {
	case healthExerciseArchive:
		return svc.archiveExercise(ctx, lang, args, apply)
	case healthPlanUpdate:
		return svc.updateTrainingPlan(ctx, lang, args, apply)
	case healthIntakeSettingsUpdate:
		return svc.updateIntakeSettings(ctx, lang, args, apply)
	default:
		return healthWriteResult{}, ext.NoContribution(string(id))
	}
}

func healthWriteUnavailable(lang string) *ext.Error {
	return &ext.Error{Code: "unavailable", Message: text(lang, "toast.unavailable")}
}

func (svc *service) archiveExercise(ctx context.Context, lang string, args wire.MCPToolArguments, apply bool) (healthWriteResult, error) {
	var a struct {
		ID       strength.ExerciseID `json:"exercise_id"`
		Archived *bool               `json:"archived"`
	}
	if err := readArgs(args, &a); err != nil || a.ID == "" || a.Archived == nil {
		return healthWriteResult{}, errReadArgs
	}
	st := svc.currentStrength()
	if st == nil {
		return healthWriteResult{}, healthWriteUnavailable(lang)
	}
	if apply {
		changed, err := st.SetExerciseArchived(ctx, a.ID, *a.Archived)
		if err != nil {
			return healthWriteResult{}, archiveToolError(lang, err)
		}
		key := "mcp.write.exercise.unchanged"
		if changed && *a.Archived {
			key = "mcp.write.exercise.archived"
		} else if changed {
			key = "mcp.write.exercise.restored"
		}
		return healthWriteResult{text: text(lang, key), changed: changed}, nil
	}
	exercise, err := st.ExerciseForArchive(ctx, a.ID)
	if err != nil {
		return healthWriteResult{}, archiveToolError(lang, err)
	}
	key := "mcp.write.exercise.archive"
	switch {
	case *a.Archived && exercise.ArchivedAt != nil:
		key = "mcp.write.exercise.keep_archived"
	case !*a.Archived && exercise.ArchivedAt == nil:
		key = "mcp.write.exercise.keep_available"
	case !*a.Archived:
		key = "mcp.write.exercise.restore"
	}
	// Approval cards are plain text. Keep the display name on one line and
	// strip invisible format marks from older saved names.
	name := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, exercise.Name)
	return healthWriteResult{text: fmt.Sprintf(text(lang, key), strings.Join(strings.Fields(name), " "))}, nil
}

func archiveToolError(lang string, err error) *ext.Error {
	switch {
	case errors.Is(err, strength.ErrNotFound):
		return &ext.Error{Code: "not_found", Message: text(lang, "mcp.write.exercise.missing")}
	case errors.Is(err, strength.ErrInvalidExercise):
		return errReadArgs
	default:
		return healthWriteUnavailable(lang)
	}
}

func (svc *service) updateTrainingPlan(ctx context.Context, lang string, args wire.MCPToolArguments, apply bool) (healthWriteResult, error) {
	var a struct {
		ID               strength.PlanID   `json:"plan_id"`
		ExpectedRevision int64             `json:"expected_revision"`
		Day              string            `json:"day"`
		Entries          []json.RawMessage `json:"entries"`
	}
	if err := readArgs(args, &a); err != nil || a.ID == "" || a.ExpectedRevision < 1 || len(a.Entries) == 0 {
		return healthWriteResult{}, errReadArgs
	}
	st := svc.currentStrength()
	if st == nil {
		return healthWriteResult{}, healthWriteUnavailable(lang)
	}
	update := strength.PlanUpdate{ID: a.ID, ExpectedRevision: a.ExpectedRevision, Entries: make([]strength.PlanEntry, len(a.Entries))}
	if a.Day != "" {
		// Local noon works on dates whose clocks skip midnight.
		day, err := time.ParseInLocation(time.DateOnly+" 15", a.Day+" 12", st.Location())
		if err != nil || day.Format(time.DateOnly) != a.Day || day.Year() < 1 {
			return healthWriteResult{}, errReadArgs
		}
		update.Day = day
	}
	for i, raw := range a.Entries {
		if err := readArgs(wire.MCPToolArguments(raw), &update.Entries[i]); err != nil {
			return healthWriteResult{}, err
		}
	}
	if apply {
		change, err := st.UpdatePlan(ctx, update)
		if err != nil {
			return healthWriteResult{}, planToolError(lang, err)
		}
		if !change.Changed() {
			return healthWriteResult{text: text(lang, "mcp.write.plan.unchanged")}, nil
		}
		return healthWriteResult{
			text:    fmt.Sprintf(text(lang, "mcp.write.plan.saved"), change.After.LocalDay(st.Location()), change.After.Revision),
			changed: true,
		}, nil
	}
	change, err := st.PreviewPlanUpdate(ctx, update)
	if err != nil {
		return healthWriteResult{}, planToolError(lang, err)
	}
	before, after := change.Before, change.After
	beforeDay, afterDay := before.LocalDay(st.Location()), after.LocalDay(st.Location())
	if !change.Changed() {
		return healthWriteResult{text: fmt.Sprintf(text(lang, "mcp.write.plan.keep"), beforeDay, before.Revision, len(before.Entries))}, nil
	}
	edited := 0
	details := make([]string, 0, 2)
	for i := range min(len(before.Entries), len(after.Entries)) {
		oldEntry, newEntry := before.Entries[i], after.Entries[i]
		if oldEntry == newEntry {
			continue
		}
		edited++
		if len(details) < cap(details) {
			key := "mcp.write.plan.entry"
			if oldEntry.ExerciseID != newEntry.ExerciseID {
				key = "mcp.write.plan.replaced_entry"
			}
			details = append(details, fmt.Sprintf(text(lang, key), i+1, oldEntry.Sets, oldEntry.Reps, newEntry.Sets, newEntry.Reps))
		}
	}
	summary := fmt.Sprintf(text(lang, "mcp.write.plan.preview"),
		beforeDay, afterDay, before.Revision, after.Revision, len(before.Entries), len(after.Entries), edited)
	if len(details) > 0 {
		summary += " " + strings.Join(details, " ")
	}
	return healthWriteResult{text: summary}, nil
}

func planToolError(lang string, err error) *ext.Error {
	switch {
	case errors.Is(err, strength.ErrNotFound):
		return &ext.Error{Code: "not_found", Message: text(lang, "mcp.write.plan.missing")}
	case errors.Is(err, strength.ErrPlanRevision):
		return &ext.Error{Code: "conflict", Message: text(lang, "mcp.write.plan.conflict")}
	case errors.Is(err, strength.ErrInvalidPlan):
		return &ext.Error{Code: "invalid_params", Message: text(lang, "mcp.write.plan.invalid")}
	default:
		return healthWriteUnavailable(lang)
	}
}
