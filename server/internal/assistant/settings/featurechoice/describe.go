package featurechoice

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("", modapi.Setting{Key: "assistant.feature_channel", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_feature_channel"),
		About: "Feature update channel for this assistant: stable (default), beta, or dev. Switching to beta or dev may enable trial features and requires owner confirmation.",
		Value: `"stable", "beta", or "dev"`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "choice:stable",
	}})
	describe.Setting("title_sidebar_derived_nav", modapi.Setting{Key: "assistant.sidebar_derived_nav", Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_sidebar_derived_nav"),
		About: "off (the default): uses the standard unified sidebar and navigation. on: splits the sidebar into Chats, Dispatched, " +
			"and Local tabs with origin filters, inline derived work popovers, and session lineage links across connected clients. " +
			"Display only: no conversations, to-dos, or sessions are altered",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskLow, Default: "bool:false",
	}})
}
