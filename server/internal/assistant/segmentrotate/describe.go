package segmentrotate

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("", modapi.Setting{Key: "assistant.auto_fresh_segment", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_auto_fresh_segment"),
		About: "Off by default. Start a new section within an idle long-running chat, keeping its earlier messages and carrying a summary forward. Only named fields change; the file still supplies the other policy settings.",
		Value: fmt.Sprintf("partial object {enabled?, idle_minutes? (%d–%d, default %d), min_compactions? (0–%d, default %d), max_items? (0–%d, default %d), max_tokens? (0–%d, default %d)}",
			MinIdleMinutes, MaxIdleMinutes, DefaultIdleMinutes,
			MaxMinCompactions, DefaultMinCompactions,
			MaxItemsLimit, DefaultMaxItems, MaxTokensLimit, DefaultMaxTokens),
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "policy:disabled_segment_rotation",
	}})
}
