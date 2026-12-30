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
		About: "Main and direction leaders: auto-rotate to a new section (same session_id). Off by default. Segment rotation keeps earlier messages in an idle long-running chat and carries a summary forward; only named fields change while the file supplies other policy settings.",
		Value: fmt.Sprintf("partial object {enabled?, idle_minutes? (%d–%d, default %d), min_compactions? (0–%d, default %d), max_items? (0–%d, default %d), max_tokens? (0–%d, default %d)}",
			MinIdleMinutes, MaxIdleMinutes, DefaultIdleMinutes,
			MaxMinCompactions, DefaultMinCompactions,
			MaxItemsLimit, DefaultMaxItems, MaxTokensLimit, DefaultMaxTokens),
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "policy:disabled_segment_rotation",
	}})
}
