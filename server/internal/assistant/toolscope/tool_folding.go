package toolscope

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// SetToolFolding builds the change for assistant.tool_folding (boolean). The product default is on
// (an unset value reads as on via toolfold.ToolFoldingEnabled); explicit false is the byte-identical rollback.
// On a no-op it returns a non-empty summary and nil card/apply.
func SetToolFolding(ctx context.Context, raw json.RawMessage, h SettingsHost) (summary string, cardText func(l i18n.Lang) string, apply func(ctx context.Context) (string, error), err error) {
	var on bool
	if err = json.Unmarshal(raw, &on); err != nil {
		return "", nil, nil, errors.New("value must be true or false")
	}
	before := h.ToolSettings(ctx).Folds()
	if on == before {
		return "assistant.tool_folding is unchanged", nil, nil, nil
	}
	cardText = func(l i18n.Lang) string {
		word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
		return i18n.T(l, "assistant-settings_tool.change_tool_folding",
			i18n.Args{"before": i18n.T(l, word[before]), "after": i18n.T(l, word[on])})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := h.UpdateToolSettings(ctx, func(v *Settings) error { v.Fold(on); return nil }); err != nil {
			return "", err
		}
		return fmt.Sprintf("assistant.tool_folding is %v: running conversations are sent their new tool list now.", on), nil
	}
	return "", cardText, apply, nil
}

// SetToolFoldingSensitive builds the change for assistant.tool_folding_sensitive (exclude|fold, default exclude).
func SetToolFoldingSensitive(ctx context.Context, raw json.RawMessage, h SettingsHost) (summary string, cardText func(l i18n.Lang) string, apply func(ctx context.Context) (string, error), err error) {
	var mode string
	if err = json.Unmarshal(raw, &mode); err != nil {
		return "", nil, nil, errors.New("value must be exclude or fold")
	}
	mode, ok := toolfold.NormalizeSensitiveMode(mode)
	if !ok {
		return "", nil, nil, errors.New("value must be exclude or fold")
	}
	before := h.ToolSettings(ctx).SensitiveMode()
	if mode == before {
		return "assistant.tool_folding_sensitive is unchanged", nil, nil, nil
	}
	cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_tool_folding_sensitive", i18n.Args{
			"before": i18n.T(l, "assistant-settings_tool.tool_folding_sensitive_"+before),
			"after":  i18n.T(l, "assistant-settings_tool.tool_folding_sensitive_"+mode)})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := h.UpdateToolSettings(ctx, func(v *Settings) error { v.TreatSensitive(mode); return nil }); err != nil {
			return "", err
		}
		return fmt.Sprintf("assistant.tool_folding_sensitive is %s now.", mode), nil
	}
	return "", cardText, apply, nil
}
