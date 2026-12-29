package agentnaming

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("", modapi.Setting{Key: "assistant.agent_auto_naming", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_agent_auto_naming"),
		About: "Automatically replace placeholder Agent session names with descriptive titles while keeping manual titles untouched (default true).",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureBasic,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
}
