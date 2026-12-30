package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

type waterSettingsPatch struct {
	Goal         *int    `json:"goal_ml"`
	Cup          *int    `json:"cup_ml"`
	Remind       *bool   `json:"remind"`
	Start        *string `json:"start"`
	End          *string `json:"end"`
	Interval     *int    `json:"interval_minutes"`
	Weekends     *bool   `json:"weekends"`
	StopWhenDone *bool   `json:"stop_when_done"`
}

type proteinSettingsPatch struct {
	Goal *int `json:"goal_g"`
}

type intakeSettingsPatch struct {
	water   waterSettingsPatch
	protein proteinSettingsPatch
}

func decodeIntakeSettingsPatch(args wire.MCPToolArguments) (intakeSettingsPatch, error) {
	var groups struct {
		Water   json.RawMessage `json:"water"`
		Protein json.RawMessage `json:"protein"`
	}
	if err := readArgs(args, &groups); err != nil || (len(groups.Water) == 0 && len(groups.Protein) == 0) {
		return intakeSettingsPatch{}, errReadArgs
	}
	var patch intakeSettingsPatch
	if len(groups.Water) != 0 {
		if err := readArgs(wire.MCPToolArguments(groups.Water), &patch.water); err != nil || patch.water == (waterSettingsPatch{}) {
			return intakeSettingsPatch{}, errReadArgs
		}
	}
	if len(groups.Protein) != 0 {
		if err := readArgs(wire.MCPToolArguments(groups.Protein), &patch.protein); err != nil || patch.protein == (proteinSettingsPatch{}) {
			return intakeSettingsPatch{}, errReadArgs
		}
	}
	return patch, nil
}

func (p intakeSettingsPatch) merge(settings *intake.Settings, onField func(string, any, any)) {
	patchIntakeField(&settings.Water.Goal, p.water.Goal, "mcp.write.intake.water_goal", onField)
	patchIntakeField(&settings.Water.Cup, p.water.Cup, "mcp.write.intake.water_cup", onField)
	patchIntakeField(&settings.Protein.Goal, p.protein.Goal, "mcp.write.intake.protein_goal", onField)
	patchIntakeField(&settings.Water.Remind, p.water.Remind, "mcp.write.intake.remind", onField)
	patchIntakeField(&settings.Water.Start, p.water.Start, "mcp.write.intake.start", onField)
	patchIntakeField(&settings.Water.End, p.water.End, "mcp.write.intake.end", onField)
	patchIntakeField(&settings.Water.Interval, p.water.Interval, "mcp.write.intake.interval", onField)
	patchIntakeField(&settings.Water.Weekends, p.water.Weekends, "mcp.write.intake.weekends", onField)
	patchIntakeField(&settings.Water.StopWhenDone, p.water.StopWhenDone, "mcp.write.intake.stop_when_done", onField)
}

func patchIntakeField[T int | bool | string](current, next *T, label string, onField func(string, any, any)) {
	if next == nil {
		return
	}
	if onField != nil {
		onField(label, *current, *next)
	}
	*current = *next
}

func (svc *service) updateIntakeSettings(ctx context.Context, lang string, args wire.MCPToolArguments, apply bool) (healthWriteResult, error) {
	patch, err := decodeIntakeSettingsPatch(args)
	if err != nil {
		return healthWriteResult{}, err
	}
	in := svc.currentIntake()
	if in == nil {
		return healthWriteResult{}, healthWriteUnavailable(lang)
	}
	if apply {
		changed, err := in.UpdateSettings(ctx, func(settings *intake.Settings) error {
			patch.merge(settings, nil)
			return nil
		})
		if err != nil {
			return healthWriteResult{}, intakeSettingsToolError(lang, err)
		}
		key := "mcp.write.intake.unchanged"
		if changed {
			key = "mcp.write.intake.saved"
		}
		return healthWriteResult{text: text(lang, key), changed: changed}, nil
	}
	current, err := in.Settings(ctx)
	if err != nil {
		return healthWriteResult{}, intakeSettingsToolError(lang, err)
	}
	next := current
	var fields []string
	patch.merge(&next, func(label string, before, after any) {
		value := intakeSettingText(lang, after)
		if before != after {
			value = intakeSettingText(lang, before) + " → " + value
		}
		fields = append(fields, fmt.Sprintf(text(lang, "mcp.write.intake.field"), text(lang, label), value))
	})
	if err := next.Validate(); err != nil {
		return healthWriteResult{}, intakeSettingsToolError(lang, err)
	}
	key := "mcp.write.intake.preview"
	if next == current {
		key = "mcp.write.intake.keep"
	}
	return healthWriteResult{text: fmt.Sprintf(text(lang, key), strings.Join(fields, text(lang, "mcp.write.intake.separator")))}, nil
}

func intakeSettingText(lang string, value any) string {
	if on, ok := value.(bool); ok {
		if on {
			return text(lang, "mcp.write.intake.on")
		}
		return text(lang, "mcp.write.intake.off")
	}
	return fmt.Sprint(value)
}

func intakeSettingsToolError(lang string, err error) *ext.Error {
	if errors.Is(err, intake.ErrInvalidSettings) {
		return &ext.Error{Code: "invalid_params", Message: text(lang, "mcp.write.intake.invalid")}
	}
	return healthWriteUnavailable(lang)
}
